package netenv

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
)

const (
	pacMaxBytes = 1 << 20
	pacTimeout  = 3 * time.Second
)

// pacHelpers are the functions every PAC script may call. dnsResolve and
// myIpAddress are provided by Go. The date and time predicates answer true:
// proxy choice by time of day is not supported.
const pacHelpers = `
function isPlainHostName(h) { return h.indexOf('.') < 0; }
function dnsDomainIs(h, d) { return h.length >= d.length && h.substring(h.length - d.length) === d; }
function localHostOrDomainIs(h, d) { return h === d || d.lastIndexOf(h + '.', 0) === 0; }
function isResolvable(h) { return dnsResolve(h) !== null; }
function dnsDomainLevels(h) { return h.split('.').length - 1; }
function convert_addr(a) {
  var p = a.split('.');
  return ((p[0] & 255) << 24 | (p[1] & 255) << 16 | (p[2] & 255) << 8 | (p[3] & 255)) >>> 0;
}
function isInNet(h, pattern, mask) {
  var ip = /^\d+\.\d+\.\d+\.\d+$/.test(h) ? h : dnsResolve(h);
  if (ip === null) return false;
  return (convert_addr(ip) & convert_addr(mask)) >>> 0 === (convert_addr(pattern) & convert_addr(mask)) >>> 0;
}
function shExpMatch(s, e) {
  var re = e.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.');
  return new RegExp('^' + re + '$').test(s);
}
function weekdayRange() { return true; }
function dateRange() { return true; }
function timeRange() { return true; }
function alert() {}
`

const pacAnswerAge = 30 * time.Second

// pacScript is a loaded PAC file. It runs in interpreters with no access to
// files or the network beyond name lookups. Each evaluation takes its own, so a
// slow lookup holds nobody else up.
type pacScript struct {
	sum  string
	prog *goja.Program
	vms  sync.Pool // *pacVM

	mu       sync.Mutex
	cache    map[string][]*url.URL
	cachedAt time.Time  // when the cache was last emptied
	lastGood []*url.URL // the latest answer that named a proxy
}

type pacVM struct {
	vm   *goja.Runtime
	find goja.Callable
	seen map[string]goja.Value // name lookups of the current run
}

func (p *pacScript) hash() string {
	if p == nil {
		return ""
	}
	return p.sum
}

// loadPAC fetches the script directly, never through a proxy.
func loadPAC(ctx context.Context, rawURL string, roots *x509.CertPool) (*pacScript, error) {
	ctx, cancel := context.WithTimeout(ctx, pacTimeout)
	defer cancel()
	// The URL can carry a token, so no error here repeats it.
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("pac: the address is not a valid URL")
	}
	var body io.ReadCloser
	switch u.Scheme {
	case "file":
		if body, err = os.Open(filePath(u, runtime.GOOS)); err != nil {
			return nil, fmt.Errorf("pac: %w", err)
		}
	case "http", "https":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, errors.New("pac: the address is not a valid URL")
		}
		tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
		resp, err := (&http.Client{Transport: tr}).Do(req) // #nosec G704 -- the URL is the OS proxy setting
		if err != nil {
			var failed *url.Error
			if errors.As(err, &failed) {
				err = failed.Err
			}
			return nil, fmt.Errorf("pac: %s: %w", u.Host, err)
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("pac: HTTP %d", resp.StatusCode)
		}
		body = resp.Body
	default:
		return nil, fmt.Errorf("pac: unsupported scheme %q", u.Scheme)
	}
	defer func() { _ = body.Close() }()
	src, err := io.ReadAll(io.LimitReader(body, pacMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	if !utf8.Valid(src) { // older scripts carry Latin-1 comments
		runes := make([]rune, len(src))
		for i, c := range src {
			runes[i] = rune(c)
		}
		src = []byte(string(runes))
	}
	return compilePAC(string(src))
}

// filePath is the local path a file: URL names.
func filePath(u *url.URL, goos string) string {
	if goos != "windows" {
		return u.Path
	}
	// "file://C:/proxy.pac", as Windows settings often have it: a drive, not
	// a server.
	if len(u.Host) == 2 && u.Host[1] == ':' {
		return u.Host + u.Path
	}
	if u.Host != "" && u.Host != "localhost" {
		return `\\` + u.Host + strings.ReplaceAll(u.Path, "/", `\`)
	}
	if len(u.Path) >= 3 && u.Path[0] == '/' && u.Path[2] == ':' {
		return u.Path[1:]
	}
	return u.Path
}

func compilePAC(src string) (*pacScript, error) {
	prog, err := goja.Compile("proxy.pac", pacHelpers+"\n"+src, false)
	if err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	sum := sha256.Sum256([]byte(src))
	p := &pacScript{sum: hex.EncodeToString(sum[:8]), prog: prog, cache: map[string][]*url.URL{}}
	first, err := p.newVM()
	if err != nil {
		return nil, err
	}
	p.vms.Put(first)
	return p, nil
}

func (p *pacScript) newVM() (v *pacVM, err error) {
	defer func() {
		if r := recover(); r != nil {
			v, err = nil, fmt.Errorf("pac: script failed: %v", r)
		}
	}()
	vm := goja.New()
	vm.SetMaxCallStackSize(256)
	seen := map[string]goja.Value{} // one lookup per name and run
	if err := vm.Set("dnsResolve", func(host string) goja.Value {
		if v, ok := seen[host]; ok {
			return v
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		v := goja.Null()
		if ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host); err == nil && len(ips) > 0 {
			v = vm.ToValue(ips[0].String())
		}
		if len(seen) >= 100 {
			clear(seen)
		}
		seen[host] = v
		return v
	}); err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	if err := vm.Set("myIpAddress", myIPAddress); err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	stop := time.AfterFunc(pacTimeout, func() { vm.Interrupt("timeout") })
	defer stop.Stop()
	if _, err := vm.RunProgram(p.prog); err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	find, ok := goja.AssertFunction(vm.Get("FindProxyForURL"))
	if !ok {
		return nil, errors.New("pac: no FindProxyForURL function")
	}
	return &pacVM{vm: vm, find: find, seen: seen}, nil
}

// myIPAddress is the address the machine would use to reach the internet. No
// packet is sent: a UDP "connection" only picks a route.
func myIPAddress() string {
	c, err := (&net.Dialer{}).DialContext(context.Background(), "udp4", "192.0.2.1:9")
	if err != nil {
		return "127.0.0.1"
	}
	defer func() { _ = c.Close() }()
	host, _, err := net.SplitHostPort(c.LocalAddr().String())
	if err != nil {
		return "127.0.0.1"
	}
	return host
}

// evaluate runs the script once. Only a string answer is accepted: reading
// anything else would run more of the script outside the time limit.
func (p *pacScript) evaluate(key, host string) (answer string, err error) {
	v, _ := p.vms.Get().(*pacVM)
	if v == nil {
		if v, err = p.newVM(); err != nil {
			return "", err
		}
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("pac: script failed: %v", r)
		}
	}()
	clear(v.seen)
	stop := time.AfterFunc(pacTimeout, func() { v.vm.Interrupt("timeout") })
	defer stop.Stop()
	res, err := v.find(goja.Undefined(), v.vm.ToValue(key), v.vm.ToValue(host))
	if err != nil {
		return "", fmt.Errorf("pac: %w", err)
	}
	str, ok := res.(goja.String)
	if !ok {
		return "", errors.New("pac: FindProxyForURL did not return a string")
	}
	answer = str.String()
	if stop.Stop() { // an interpreter that may have been interrupted is dropped
		p.vms.Put(v)
	}
	return answer, nil
}

// proxiesFor asks the script about u. Only the scheme and host are passed on,
// as browsers do for https. When the script fails, the latest proxy it named is
// used, so that a host with slow name servers cannot steer around the proxy.
// A failure is not remembered: the next request asks again.
func (p *pacScript) proxiesFor(u *url.URL) []*url.URL {
	host := u.Host
	if port := u.Port(); port != "" && port == map[string]string{"http": "80", "https": "443"}[u.Scheme] {
		host = strings.TrimSuffix(host, ":"+port) // as a browser writes the URL
	}
	key := u.Scheme + "://" + host + "/"
	p.mu.Lock()
	// An answer can depend on name lookups, so it is not kept for long.
	if now := time.Now(); now.Sub(p.cachedAt) > pacAnswerAge {
		clear(p.cache)
		p.cachedAt = now
	}
	v, ok := p.cache[key]
	p.mu.Unlock()
	if ok {
		return append([]*url.URL{}, v...)
	}
	answer, err := p.evaluate(key, u.Hostname())

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		slog.Warn("proxy auto-config script failed", "err", err)
		return append([]*url.URL{}, p.lastGood...)
	}
	out := parsePACResult(answer)
	for _, proxy := range out {
		if proxy != nil {
			p.lastGood = out
			break
		}
	}
	if len(p.cache) >= 1000 {
		clear(p.cache)
	}
	p.cache[key] = out
	return append([]*url.URL{}, out...)
}

// parsePACResult reads "PROXY a:1; SOCKS5 b:2; DIRECT". A nil entry is DIRECT.
func parsePACResult(s string) (out []*url.URL) {
	for _, part := range strings.Split(s, ";") {
		f := strings.Fields(part)
		if len(f) == 0 {
			continue
		}
		kind := strings.ToUpper(f[0])
		if kind == "DIRECT" {
			out = append(out, nil)
			continue
		}
		scheme := map[string]string{"PROXY": "http", "HTTP": "http", "HTTPS": "https", "SOCKS": "socks5", "SOCKS5": "socks5"}[kind]
		if scheme == "" || len(f) < 2 {
			continue
		}
		if u := parseProxy(scheme + "://" + f[1]); u != nil {
			out = append(out, u)
		}
	}
	return out
}
