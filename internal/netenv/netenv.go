// Package netenv makes outbound connections follow the machine's network
// settings: trusted certificates, proxies and PAC files. It notices when they
// change and rebuilds connections, so no restart or configuration is needed.
package netenv

import (
	"context"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	checkEvery   = 30 * time.Second // how old settings may get before a re-check
	forceEvery   = 2 * time.Second  // floor between re-checks after failures
	pacMaxAge    = 5 * time.Minute
	deadProxyFor = time.Minute
)

// Options replaces the manager's view of the machine. The zero value reads
// environment variables only.
type Options struct {
	Getenv func(string) string
	// System returns the OS proxy settings. nil skips them.
	System func(context.Context) SystemProxy
	// BaseRoots is the OS certificate store. nil leaves Go's default
	// verification in charge and ignores CA files.
	BaseRoots *x509.CertPool
	// SystemCA lists the files the OS store is made of, on a system where Go
	// reads them only once. When one of them holds a certificate, trust is
	// built from these files and not from BaseRoots, so a CA that IT removed
	// stops being trusted without a restart.
	SystemCA func() []string
	// Addresses describes the network interfaces; a change means a new network.
	Addresses func() string
	LookupIP  func(context.Context, string) ([]net.IPAddr, error)
	Now       func() time.Time
}

// Manager holds the current network settings.
type Manager struct {
	opts Options

	mu      sync.Mutex
	state   *state
	checked time.Time
	pacAt   time.Time     // when the PAC script was last fetched
	reading chan struct{} // open while the settings are read again

	systemCARead atomic.Bool // the system CA files have been the store once
}

// state is one immutable reading of the settings.
type state struct {
	gen     uint64
	print   string
	roots   *x509.CertPool // nil: default verification
	caInfo  []string       // "path (n certificates)"
	caPrint string         // moves when a CA file changes
	env     envProxy
	system  SystemProxy
	pac     *pacScript

	dead sync.Map // proxy URL -> time it stops being skipped
	// directOK is set once a connection around a proxy worked: this network
	// does not need the proxy, so a dead one is left alone for its full time.
	directOK atomic.Bool

	synthMu    sync.Mutex
	synthKnown bool      // a lookup answered
	synthAt    time.Time // the latest lookup
	synthetic  bool

	envOnce sync.Once
	envFunc func(*url.URL) (*url.URL, error)
}

// New returns a Manager over opts.
func New(opts Options) *Manager {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Addresses == nil {
		opts.Addresses = func() string { return "" }
	}
	if opts.LookupIP == nil {
		opts.LookupIP = net.DefaultResolver.LookupIPAddr
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Manager{opts: opts}
}

var defaultManager atomic.Pointer[Manager]

// Default is the process-wide manager. Until Init runs it reads environment
// variables only, which keeps tests independent of the machine.
func Default() *Manager {
	if m := defaultManager.Load(); m != nil {
		return m
	}
	defaultManager.CompareAndSwap(nil, New(Options{}))
	return defaultManager.Load()
}

// SetDefault replaces the process-wide manager and returns the previous one.
func SetDefault(m *Manager) (previous *Manager) {
	return defaultManager.Swap(m)
}

// Init makes Default follow the machine's certificate store, proxy settings and
// network interfaces. Call it first in main: it must run before anything reads
// the system certificate pool.
func Init() *Manager {
	m := New(Options{
		System:    systemProxy,
		BaseRoots: systemRoots(),
		SystemCA:  systemCAPaths,
		Addresses: interfaceAddresses,
	})
	SetDefault(m)
	return m
}

// current returns the settings, re-reading them once they are older than maxAge.
// One read runs at a time, on its own: the caller that started it waits for
// it, and so do those who just saw a failure. The rest carry on with the old
// settings. Nobody waits past their own deadline.
func (m *Manager) current(ctx context.Context, maxAge time.Duration) *state {
	mine := false // this caller started the read
	m.mu.Lock()
	for {
		if m.state != nil && m.fresh(maxAge) {
			defer m.mu.Unlock()
			return m.state
		}
		if m.reading == nil {
			m.reading, mine = make(chan struct{}), true
			// A caller that gives up must not leave everyone with half-read
			// settings, so the read does not end with it.
			go m.refresh(context.WithoutCancel(ctx), maxAge, m.reading)
		}
		old, done := m.state, m.reading
		m.mu.Unlock()
		if old != nil && maxAge >= checkEvery && !mine {
			return old
		}
		select {
		case <-done:
			if mine {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.state
			}
		case <-ctx.Done():
			if old != nil {
				return old
			}
			// No settings yet, and this caller is out of time: whatever it
			// does next ends on its context. It gets empty settings for that.
			return &state{}
		}
		m.mu.Lock()
	}
}

// refresh takes one new reading and closes done.
func (m *Manager) refresh(ctx context.Context, maxAge time.Duration, done chan struct{}) {
	m.mu.Lock()
	prev, pacAt := m.state, m.pacAt
	m.mu.Unlock()
	next := prev
	defer func() {
		if r := recover(); r != nil {
			slog.Error("reading the network settings failed", "reason", fmt.Sprint(r))
			if next == nil {
				next = &state{}
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if prev == nil || next.print != prev.print {
			if prev != nil {
				next.gen = prev.gen + 1
				slog.Info("network settings changed", "proxy", next.proxySummary(), "caFiles", next.caInfo)
			}
			m.state = next
		}
		m.checked, m.pacAt, m.reading = m.opts.Now(), pacAt, nil
		close(done)
	}()
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pacAge := pacMaxAge
	if maxAge < checkEvery {
		// A request just failed: the script may have changed.
		pacAge = checkEvery
	}
	next, pacAt = m.read(readCtx, prev, pacAt, pacAge)
}

// fresh reports whether the settings are young enough to use. After a failure
// (a maxAge below checkEvery) a PAC script is the exception: it may have
// changed on the server, which no local check shows. Callers hold m.mu.
func (m *Manager) fresh(maxAge time.Duration) bool {
	now := m.opts.Now()
	s := m.state
	if maxAge < checkEvery && s.system.PACURL != "" && s.env.empty() && now.Sub(m.pacAt) >= checkEvery {
		return false
	}
	return now.Sub(m.checked) < maxAge
}

// read takes a new reading. pacAge is how old the PAC script, or a failed
// attempt to fetch it, may be before it is fetched again.
func (m *Manager) read(ctx context.Context, prev *state, pacAt time.Time, pacAge time.Duration) (*state, time.Time) {
	s := &state{env: readEnvProxy(m.opts.Getenv)}
	if m.opts.System != nil {
		if s.system = m.opts.System(ctx); s.system.unread {
			s.system = SystemProxy{}
			if prev != nil {
				s.system = prev.system
			}
		}
	}
	s.roots, s.caInfo, s.caPrint = m.loadRoots(prev)
	caPrint := s.caPrint
	addrs := m.opts.Addresses()

	base := strings.Join([]string{s.env.print(), s.system.print(), caPrint, addrs}, "\x00")
	if s.system.PACURL != "" && s.env.empty() {
		// The script is fetched again when anything else changes or it ages out.
		// A failed fetch keeps the old script only on the same network, and an
		// unreachable script is not asked for again on every re-check.
		same := prev != nil && strings.HasPrefix(prev.print, base+"\x00")
		if now := m.opts.Now(); same && now.Sub(pacAt) < pacAge {
			s.pac = prev.pac
		} else {
			pac, err := loadPAC(ctx, s.system.PACURL, s.roots)
			switch {
			case err == nil:
				s.pac = pac
			case same:
				s.pac = prev.pac
			default:
				slog.Warn("proxy auto-config unavailable, connecting directly", "reason", pacLoadFailure(err))
			}
			pacAt = now
		}
	}
	s.print = base + "\x00" + s.pac.hash()
	return s, pacAt
}

// Generation counts settings changes. Anything that remembers failures should
// forget them when it moves.
func (m *Manager) Generation() uint64 {
	return m.current(context.Background(), checkEvery).gen
}

// RootCAs is the pool to verify servers against, or nil for Go's default.
func (m *Manager) RootCAs() *x509.CertPool {
	return m.current(context.Background(), checkEvery).roots
}

// BrowserProxy returns Chromium flag values for a proxy set by environment
// variables. Both are empty otherwise: Chromium reads system settings itself.
// Each scheme gets its own proxy, and one with none set goes direct, as in the
// server's own requests.
func (m *Manager) BrowserProxy() (server, bypass string) {
	s := m.current(context.Background(), checkEvery)
	// Chromium takes no credentials on the command line and does its own DNS
	// for every SOCKS 5 proxy.
	show := func(u *url.URL) string {
		if u == nil {
			return ""
		}
		scheme := u.Scheme
		if scheme == "socks5h" {
			scheme = "socks5"
		}
		return scheme + "://" + u.Host
	}
	plain, secure := show(s.env.http), show(s.env.https)
	switch {
	case plain == "" && secure == "":
		return "", ""
	case plain == secure:
		server = secure
	case plain == "":
		server = "https=" + secure
	case secure == "":
		server = "http=" + plain
	default:
		server = "http=" + plain + ";https=" + secure
	}
	return server, browserBypass(s.env.noProxy)
}

// browserBypass turns NO_PROXY into Chromium's list, where a domain does not
// cover its subdomains unless a wildcard says so.
func browserBypass(noProxy string) string {
	// The targets isLocalTarget keeps direct, in Chromium's syntax.
	out := []string{"<local>", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "[fc00::]/7"}
	for _, suffix := range internalSuffixes {
		out = append(out, "*"+suffix)
	}
	for _, e := range strings.Split(noProxy, ",") {
		e = strings.TrimSpace(e)
		switch {
		case e == "":
		case e == "*" || strings.ContainsAny(e, "/*:") || net.ParseIP(e) != nil:
			out = append(out, e)
		case strings.HasPrefix(e, "."):
			out = append(out, "*"+e)
		default:
			out = append(out, e, "*."+e)
		}
	}
	return strings.Join(out, ";")
}

// Proxied reports whether a request to host, over http or https, would first go
// to a proxy.
func (m *Manager) Proxied(host string) bool {
	s := m.current(context.Background(), checkEvery)
	for _, scheme := range []string{"https", "http"} {
		if s.proxiesFor(&url.URL{Scheme: scheme, Host: host})[0] != nil {
			return true
		}
	}
	return false
}

// ProxiedURL reports whether a request to u would first go to a proxy. Unlike
// Proxied it asks for u itself: a PAC script may route by scheme, port or path.
func (m *Manager) ProxiedURL(u *url.URL) bool {
	routes := m.current(context.Background(), checkEvery).proxiesFor(u)
	return len(routes) > 0 && routes[0] != nil
}

// MayProxy reports whether any route for u is a proxy, first or later. A name
// this machine cannot resolve may still be reached that way.
func (m *Manager) MayProxy(u *url.URL) bool {
	for _, p := range m.current(context.Background(), checkEvery).proxiesFor(u) {
		if p != nil {
			return true
		}
	}
	return false
}

// RoutesThrough reports whether server, in the form of Chromium's proxy-server
// setting, is where the settings send u first. A proxy they name only after a
// direct connection, or after another proxy that is in use, does not count.
func (m *Manager) RoutesThrough(u *url.URL, server string) bool {
	s := m.current(context.Background(), checkEvery)
	now := m.opts.Now()
	for _, p := range s.proxiesFor(u) {
		if p == nil {
			return false
		}
		if until, ok := s.dead.Load(p.String()); ok && now.Before(until.(time.Time)) {
			continue // skipped by the transport too
		}
		return p.Scheme+"://"+p.Host == server
	}
	return false
}

// Status is a secret-free summary for diagnostics.
type Status struct {
	Proxy           string   `json:"proxy"`
	ExtraCAFiles    []string `json:"extraCaFiles"`
	SettingsChanges uint64   `json:"settingsChanges"`
}

// Status reports the settings in use.
func (m *Manager) Status() Status {
	s := m.current(context.Background(), checkEvery)
	return Status{Proxy: s.proxySummary(), ExtraCAFiles: append([]string{}, s.caInfo...), SettingsChanges: s.gen}
}

func (s *state) proxySummary() string {
	show := func(u *url.URL) string { return u.Scheme + "://" + u.Host }
	switch {
	case s.env.https != nil:
		return "environment: " + show(s.env.https)
	case s.env.http != nil:
		return "environment: " + show(s.env.http)
	case s.pac != nil:
		return "auto-config (PAC)"
	case s.system.HTTPS != nil:
		return "system: " + show(s.system.HTTPS)
	case s.system.HTTP != nil:
		return "system: " + show(s.system.HTTP)
	default:
		return "none"
	}
}

// SyntheticDNS reports whether this network answers public names with
// stand-in addresses from 198.18.0.0/15, as some VPN and tunnel clients do.
func (m *Manager) SyntheticDNS(ctx context.Context) bool {
	s := m.current(ctx, checkEvery)
	s.synthMu.Lock()
	defer s.synthMu.Unlock()
	// A failed lookup is tried again: on a network just joined, DNS may not be
	// up yet.
	if now := m.opts.Now(); !s.synthKnown && (s.synthAt.IsZero() || now.Sub(s.synthAt) >= forceEvery) {
		s.synthAt = now
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		ips, err := m.opts.LookupIP(ctx, "example.com")
		s.synthKnown = err == nil
		for _, ip := range ips {
			if err == nil && IsSyntheticIP(ip.IP) {
				s.synthetic = true
			}
		}
	}
	return s.synthetic
}

// IsSyntheticIP reports whether ip is in the benchmark range tunnel clients use
// for stand-in DNS answers.
func IsSyntheticIP(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

// interfaceAddresses lists the IPv4 addresses of the interfaces that are up.
// IPv6 is left out: its temporary addresses rotate on an unchanged network.
func interfaceAddresses() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var out []string
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, fmt.Sprintf("%s=%s", i.Name, n.String()))
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
