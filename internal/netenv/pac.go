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
	"github.com/dop251/goja/parser"
)

const (
	pacMaxBytes = 1 << 20
	pacTimeout  = 3 * time.Second
)

// pacHelpers are the functions every PAC script may call. dnsResolve and
// myIpAddress are provided by Go. A range whose start lies after its end wraps
// around: weekdayRange("FRI", "MON") covers the weekend.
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
var pacDays = {SUN: 0, MON: 1, TUE: 2, WED: 3, THU: 4, FRI: 5, SAT: 6};
var pacMonths = {JAN: 0, FEB: 1, MAR: 2, APR: 3, MAY: 4, JUN: 5, JUL: 6, AUG: 7, SEP: 8, OCT: 9, NOV: 10, DEC: 11};
function pacBetween(v, lo, hi) { return lo <= hi ? lo <= v && v <= hi : v >= lo || v <= hi; }
function pacArgs(a) {
  var list = Array.prototype.slice.call(a);
  var gmt = list.length > 0 && list[list.length - 1] === 'GMT';
  if (gmt) list.pop();
  return {list: list, gmt: gmt};
}
function weekdayRange() {
  var a = pacArgs(arguments), now = new Date();
  if (a.list.length < 1 || a.list.length > 2) return false;
  var lo = pacDays[String(a.list[0]).toUpperCase()];
  var hi = a.list.length > 1 ? pacDays[String(a.list[1]).toUpperCase()] : lo;
  if (lo === undefined || hi === undefined) return false;
  return pacBetween(a.gmt ? now.getUTCDay() : now.getDay(), lo, hi);
}
// dateRange takes one date or two, each a day, a month, a year, or several of
// them in that order. Both ends must name the same parts.
function dateRange() {
  var a = pacArgs(arguments), now = new Date(), n = a.list.length;
  if (n !== 1 && n !== 2 && n !== 4 && n !== 6) return false;
  var cur = a.gmt ? {y: now.getUTCFullYear(), m: now.getUTCMonth(), d: now.getUTCDate()}
                  : {y: now.getFullYear(), m: now.getMonth(), d: now.getDate()};
  function read(part) {
    var out = {};
    for (var i = 0; i < part.length; i++) {
      var num = parseInt(part[i], 10);
      if (isNaN(num)) {
        out.m = pacMonths[String(part[i]).toUpperCase()];
        if (out.m === undefined) return null;
      } else if (num >= 1 && num <= 31) {
        out.d = num;
      } else {
        out.y = num;
      }
    }
    return out;
  }
  // The sign of q - p, on the parts p names.
  function order(p, q) {
    var keys = ['y', 'm', 'd'];
    for (var i = 0; i < keys.length; i++) {
      var k = keys[i];
      if (p[k] !== undefined && q[k] !== p[k]) return q[k] < p[k] ? -1 : 1;
    }
    return 0;
  }
  var half = n === 1 ? 1 : n / 2;
  var lo = read(a.list.slice(0, half)), hi = n === 1 ? lo : read(a.list.slice(half));
  if (!lo || !hi) return false;
  var keys = ['y', 'm', 'd'];
  for (var i = 0; i < keys.length; i++) {
    if ((lo[keys[i]] === undefined) !== (hi[keys[i]] === undefined)) return false;
  }
  var fromLo = order(lo, cur) >= 0, toHi = order(hi, cur) <= 0;
  return order(lo, hi) >= 0 ? fromLo && toHi : fromLo || toHi;
}
// timeRange(h), (h1, h2), (h1, m1, h2, m2) or (h1, m1, s1, h2, m2, s2). As in
// browsers, the end hour or minute is part of the range, and the two-hour
// form does not wrap over midnight.
function timeRange() {
  var a = pacArgs(arguments), now = new Date(), n = a.list.length, v = [];
  for (var i = 0; i < n; i++) {
    v.push(Number(a.list[i]));
    if (isNaN(v[i])) return false;
  }
  var h = a.gmt ? now.getUTCHours() : now.getHours();
  var m = a.gmt ? now.getUTCMinutes() : now.getMinutes();
  var s = a.gmt ? now.getUTCSeconds() : now.getSeconds();
  var cur = h * 3600 + m * 60 + s;
  if (n === 1) return h === v[0];
  if (n === 2) return v[0] <= h && h <= v[1];
  if (n === 4) return pacBetween(cur, v[0] * 3600 + v[1] * 60, v[2] * 3600 + v[3] * 60 + 59);
  if (n === 6) return pacBetween(cur, v[0] * 3600 + v[1] * 60 + v[2], v[3] * 3600 + v[4] * 60 + v[5]);
  return false;
}
function alert() {}
`

// pacAnswerAge is how long an answer is kept. It can depend on name lookups
// and on the time of day.
const pacAnswerAge = 30 * time.Second

// pacScript is a loaded PAC file. It runs in interpreters with no access to
// files or the network beyond name lookups. Each evaluation takes its own, so a
// slow lookup holds nobody else up.
type pacScript struct {
	sum  string
	prog *goja.Program
	vms  sync.Pool        // *pacVM
	now  func() time.Time // the script's clock

	mu        sync.Mutex
	cache     map[string][]*url.URL
	cachedAt  time.Time // when the cache was last emptied
	lastProxy *url.URL  // the first proxy of the latest answer that named one

	// Name lookups of dnsResolve, kept as long as answers are: the script asks
	// again for every URL of a host.
	lookup  func(host string) string // "" when the name does not resolve
	namesMu sync.Mutex
	names   map[string]string
	namesAt time.Time
}

// resolve is dnsResolve: the first IPv4 address of host, or "".
func (p *pacScript) resolve(host string) string {
	p.namesMu.Lock()
	if now := time.Now(); now.Sub(p.namesAt) > pacAnswerAge || len(p.names) >= 1000 {
		clear(p.names)
		p.namesAt = now
	}
	ip, ok := p.names[host]
	p.namesMu.Unlock()
	if ok {
		return ip
	}
	ip = p.lookup(host)
	p.namesMu.Lock()
	p.names[host] = ip
	p.namesMu.Unlock()
	return ip
}

// lookupIPv4 asks the system resolver, for a second at most.
func lookupIPv4(host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return ""
	}
	return ips[0].String()
}

type pacVM struct {
	vm   *goja.Runtime
	find goja.Callable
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
	var src []byte
	switch u.Scheme {
	case "file":
		// Off this goroutine: a file on a network share that stopped answering
		// can hang the read, and the time limit has to hold for it too.
		type read struct {
			src []byte
			err error
		}
		done := make(chan read, 1)
		go func() {
			src, err := readPACFile(filePath(u, runtime.GOOS))
			done <- read{src, err}
		}()
		select {
		case got := <-done:
			if src, err = got.src, got.err; err != nil {
				return nil, fmt.Errorf("pac: %w", err)
			}
		case <-ctx.Done():
			return nil, fmt.Errorf("pac: %w", ctx.Err())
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
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, pacStatus(resp.StatusCode)
		}
		if src, err = io.ReadAll(io.LimitReader(resp.Body, pacMaxBytes)); err != nil {
			return nil, fmt.Errorf("pac: %w", err)
		}
	default:
		return nil, fmt.Errorf("pac: unsupported scheme %q", u.Scheme)
	}
	if !utf8.Valid(src) { // older scripts carry Latin-1 comments
		runes := make([]rune, len(src))
		for i, c := range src {
			runes[i] = rune(c)
		}
		src = []byte(string(runes))
	}
	script, err := compilePAC(string(src))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPACScript, err)
	}
	return script, nil
}

// errPACNotAFile marks a PAC address that names a pipe, a device or a folder.
var errPACNotAFile = errors.New("pac: the address does not name a regular file")

// readPACFile reads a script on disk. Only a regular file is read: a pipe or a
// device could hold the read forever.
func readPACFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errPACNotAFile
	}
	f, err := os.Open(path) // #nosec G304 -- the path is the OS proxy setting
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, pacMaxBytes))
}

// errPACScript marks a script that was read and does not run.
var errPACScript = errors.New("pac: the script does not run")

// pacStatus is the HTTP status of a server that did not hand the script over.
type pacStatus int

func (s pacStatus) Error() string { return fmt.Sprintf("pac: HTTP %d", int(s)) }

// pacLoadFailure names why the script could not be loaded, in fixed words. The
// error itself can repeat part of the script, or an address the server
// redirected to.
func pacLoadFailure(err error) string {
	var status pacStatus
	var cert *tls.CertificateVerificationError
	var dns *net.DNSError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.Is(err, errPACScript):
		return "the script does not run"
	case errors.As(err, &status):
		return fmt.Sprintf("HTTP %d", int(status))
	case errors.As(err, &cert):
		return "the server's certificate is not trusted"
	case errors.As(err, &dns) && dns.IsNotFound:
		return "the server's name was not found"
	case errors.Is(err, os.ErrNotExist):
		return "the file was not found"
	case errors.Is(err, errPACNotAFile):
		return "the address does not name a regular file"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timed out"
	}
	return "could not be loaded"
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
	// No source maps: a script must not make this process read a file it names.
	ast, err := goja.Parse("proxy.pac", pacHelpers+"\n"+src, parser.WithDisableSourceMaps)
	if err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	prog, err := goja.CompileAST(ast, false)
	if err != nil {
		return nil, fmt.Errorf("pac: %w", err)
	}
	sum := sha256.Sum256([]byte(src))
	p := &pacScript{sum: hex.EncodeToString(sum[:8]), prog: prog, now: time.Now, cache: map[string][]*url.URL{},
		lookup: lookupIPv4, names: map[string]string{}}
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
	vm.SetParserOptions(parser.WithDisableSourceMaps) // for code the script evaluates itself
	vm.SetMaxCallStackSize(256)
	vm.SetTimeSource(func() time.Time { return p.now() })
	if err := vm.Set("dnsResolve", func(host string) goja.Value {
		if ip := p.resolve(host); ip != "" {
			return vm.ToValue(ip)
		}
		return goja.Null()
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
	return &pacVM{vm: vm, find: find}, nil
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

// proxiesFor asks the script about u. As in browsers, an https URL is passed
// without its path, and an http URL with it: a script may route by path. When
// the script fails, the latest proxy it named is used, so that a host with slow
// name servers cannot steer around the proxy. A failure is not remembered: the
// next request asks again.
func (p *pacScript) proxiesFor(u *url.URL) []*url.URL {
	host := u.Host
	if port := u.Port(); port != "" && port == map[string]string{"http": "80", "https": "443"}[u.Scheme] {
		host = strings.TrimSuffix(host, ":"+port) // as a browser writes the URL
	}
	key := u.Scheme + "://" + host + "/"
	if u.Scheme == "http" {
		if path := u.EscapedPath(); path != "" {
			key = u.Scheme + "://" + host + path
		}
		if u.RawQuery != "" {
			key += "?" + u.RawQuery
		}
	}
	// A long URL is kept by its hash, so the cache stays small.
	kept := key
	if len(kept) > 2*sha256.Size {
		sum := sha256.Sum256([]byte(key))
		kept = hex.EncodeToString(sum[:])
	}
	p.mu.Lock()
	if now := time.Now(); now.Sub(p.cachedAt) > pacAnswerAge {
		clear(p.cache)
		p.cachedAt = now
	}
	v, ok := p.cache[kept]
	p.mu.Unlock()
	if ok {
		return append([]*url.URL{}, v...)
	}
	answer, err := p.evaluate(key, u.Hostname())

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		// Not the error's own text: a script's message can repeat the URL.
		slog.Warn("proxy auto-config script failed", "reason", pacFailure(err))
		// The proxy alone, not that answer's whole list: a DIRECT in it was
		// meant for another address.
		if p.lastProxy == nil {
			return []*url.URL{}
		}
		return []*url.URL{p.lastProxy}
	}
	out := parsePACResult(answer)
	for _, proxy := range out {
		if proxy != nil {
			p.lastProxy = proxy
			break
		}
	}
	if len(p.cache) >= 1000 {
		clear(p.cache)
	}
	p.cache[kept] = out
	return append([]*url.URL{}, out...)
}

// pacFailure names the kind of failure, in fixed words.
func pacFailure(err error) string {
	var stopped *goja.InterruptedError
	var thrown *goja.Exception
	switch {
	case errors.As(err, &stopped):
		return "timed out"
	case errors.As(err, &thrown):
		return "script error"
	}
	return "no usable answer"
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
