package netenv

import (
	"net"
	"net/url"
	"path"
	"strings"

	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/idna"
)

// envProxy is the proxy the environment variables ask for.
type envProxy struct {
	http, https *url.URL
	noProxy     string
}

func (e envProxy) empty() bool { return e.http == nil && e.https == nil }

func (e envProxy) print() string {
	str := func(u *url.URL) string {
		if u == nil {
			return ""
		}
		return u.String()
	}
	return str(e.http) + "|" + str(e.https) + "|" + e.noProxy
}

func readEnvProxy(getenv func(string) string) envProxy {
	first := func(names ...string) string {
		for _, n := range names {
			if v := getenv(n); v != "" {
				return v
			}
		}
		return ""
	}
	all := first("ALL_PROXY", "all_proxy")
	return envProxy{
		http:    parseProxy(first("HTTP_PROXY", "http_proxy"), all),
		https:   parseProxy(first("HTTPS_PROXY", "https_proxy"), all),
		noProxy: first("NO_PROXY", "no_proxy"),
	}
}

// parseProxy reads the first usable value as a proxy URL. "host:port" means HTTP.
func parseProxy(values ...string) *url.URL {
	for _, v := range values {
		if v == "" {
			continue
		}
		if !strings.Contains(v, "://") {
			v = "http://" + v
		}
		u, err := url.Parse(v)
		if err != nil || u.Host == "" {
			continue
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
			return u
		}
	}
	return nil
}

// SystemProxy is the operating system's proxy configuration.
type SystemProxy struct {
	HTTP, HTTPS   *url.URL
	Exceptions    []string
	ExcludeSimple bool // hosts without a dot go direct
	PACURL        string
	// unread marks a reading that failed. It says nothing about the settings,
	// so the last reading stays in force.
	unread bool
}

func (p SystemProxy) print() string {
	var b strings.Builder
	for _, u := range []*url.URL{p.HTTP, p.HTTPS} {
		if u != nil {
			b.WriteString(u.String())
		}
		b.WriteByte('|')
	}
	b.WriteString(strings.Join(p.Exceptions, ","))
	if p.ExcludeSimple {
		b.WriteString("|simple")
	}
	b.WriteString("|" + p.PACURL)
	return b.String()
}

// proxiesFor returns what to try for u, in order. A nil entry is a direct
// connection, and the list always ends with one: a proxy that cannot be reached
// (laptop off the office network) must not stop everything. Where the firewall
// requires the proxy, the direct attempt simply fails.
func (s *state) proxiesFor(u *url.URL) []*url.URL {
	host, ok := CanonicalHost(u.Hostname())
	direct := []*url.URL{nil}
	if !ok {
		host = strings.ToLower(u.Hostname())
	}
	if isLocalTarget(host) {
		return direct
	}
	var picked []*url.URL
	switch {
	case !s.env.empty():
		if p := s.viaEnv(u); p != nil {
			picked = append(picked, p)
		}
	case s.env.noProxy != "" && s.viaEnv(u) == nil:
		// NO_PROXY holds for the OS settings too: other tools on the machine
		// already rely on it for internal names.
		return direct
	case s.pac != nil:
		// The script's own order, including where it says DIRECT.
		picked = s.pac.proxiesFor(u)
	default:
		p := s.system.HTTP
		if u.Scheme == "https" {
			p = s.system.HTTPS
		}
		if p != nil && !s.excepted(host) {
			picked = append(picked, p)
		}
	}
	for _, p := range picked {
		if p == nil {
			return picked
		}
	}
	return append(picked, nil)
}

// viaEnv returns the proxy the environment variables name for u, or nil when
// NO_PROXY excludes it. With no proxy variable set it still answers for
// NO_PROXY, through a stand-in.
func (s *state) viaEnv(u *url.URL) *url.URL {
	s.envOnce.Do(func() {
		cfg := &httpproxy.Config{NoProxy: s.env.noProxy}
		if s.env.http != nil {
			cfg.HTTPProxy = s.env.http.String()
		}
		if s.env.https != nil {
			cfg.HTTPSProxy = s.env.https.String()
		}
		if s.env.empty() {
			cfg.HTTPProxy, cfg.HTTPSProxy = "http://stand-in.invalid", "http://stand-in.invalid"
		}
		s.envFunc = cfg.ProxyFunc()
	})
	p, err := s.envFunc(u)
	if err != nil {
		return nil
	}
	return p
}

// CanonicalHost returns host the way a proxy or server would read it: Unicode
// look-alikes and ideographic dots mapped to ASCII, lower case, no trailing dot.
// It reports false for a name with no valid reading.
func CanonicalHost(host string) (string, bool) {
	host = strings.Trim(host, "[]")
	for _, r := range host {
		if r >= 0x80 {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", false
			}
			host = ascii
			break
		}
	}
	host = strings.ToLower(strings.TrimRight(host, "."))
	if host == "" || (net.ParseIP(host) == nil && (strings.HasPrefix(host, ".") || strings.Contains(host, ".."))) {
		return "", false
	}
	return host, true
}

// internalSuffixes are reserved for names inside a network.
var internalSuffixes = []string{".localhost", ".internal", ".local", ".localdomain", ".lan", ".home.arpa"}

// isLocalTarget reports hosts no proxy can reach on this machine's behalf:
// local and private addresses, single-label names and internal suffixes. A
// direct connection also keeps their credentials away from the proxy.
func isLocalTarget(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
			return true
		}
		for _, suffix := range internalSuffixes {
			if strings.HasSuffix(host, suffix) {
				return true
			}
		}
	}
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
}

func (s *state) excepted(host string) bool {
	if s.system.ExcludeSimple && !strings.Contains(host, ".") {
		return true
	}
	ip := net.ParseIP(host)
	for _, e := range s.system.Exceptions {
		e = strings.ToLower(strings.TrimSpace(e))
		switch {
		case e == "":
		case e == "<local>":
			if !strings.Contains(host, ".") {
				return true
			}
		case strings.Contains(e, "/"):
			if n := parseCIDR(e); n != nil && ip != nil && n.Contains(ip) {
				return true
			}
		case strings.ContainsAny(e, "*?"):
			if ok, err := path.Match(e, host); err == nil && ok {
				return true
			}
		case host == strings.TrimPrefix(e, ".") || strings.HasSuffix(host, "."+strings.TrimPrefix(e, ".")):
			return true
		}
	}
	return false
}

// parseCIDR also accepts the short form macOS writes, such as "169.254/16".
func parseCIDR(s string) *net.IPNet {
	addr, bits, ok := strings.Cut(s, "/")
	if !ok {
		return nil
	}
	if !strings.Contains(addr, ":") {
		for strings.Count(addr, ".") < 3 {
			addr += ".0"
		}
	}
	_, n, err := net.ParseCIDR(addr + "/" + bits)
	if err != nil {
		return nil
	}
	return n
}
