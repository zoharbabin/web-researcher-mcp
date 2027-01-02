package netenv

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// machine is a fake host whose settings a test can change.
type machine struct {
	mu     sync.Mutex
	env    map[string]string
	system SystemProxy
	addrs  string
	now    time.Time
}

func newMachine() *machine {
	return &machine{env: map[string]string{}, now: time.Unix(1_000_000, 0)}
}

func (m *machine) set(k, v string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.env[k] = v
}

func (m *machine) advance(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = m.now.Add(d)
}

func (m *machine) manager() *Manager {
	return New(Options{
		Getenv:    func(k string) string { m.mu.Lock(); defer m.mu.Unlock(); return m.env[k] },
		System:    func(context.Context) SystemProxy { m.mu.Lock(); defer m.mu.Unlock(); return m.system },
		Addresses: func() string { m.mu.Lock(); defer m.mu.Unlock(); return m.addrs },
		Now:       func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return m.now },
		BaseRoots: x509.NewCertPool(),
	})
}

// origin is a TLS server whose certificate (for example.com) no store knows.
func origin(t *testing.T) (srv *httptest.Server, caFile string) {
	t.Helper()
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "origin")
	}))
	t.Cleanup(srv.Close)
	caFile = filepath.Join(t.TempDir(), "corp-ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, caFile
}

// dialTo sends every direct connection to srv, whatever the URL names.
func dialTo(srv *httptest.Server) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
}

// proxyServer answers plain requests with its name and tunnels CONNECT to srv.
func proxyServer(t *testing.T, name string, srv *httptest.Server) *httptest.Server {
	t.Helper()
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			_, _ = io.WriteString(w, name)
			return
		}
		up, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		down, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, down); _ = up.Close() }()
		go func() { _, _ = io.Copy(down, up); _ = down.Close() }()
	}))
	t.Cleanup(p.Close)
	return p
}

func get(t *testing.T, rt http.RoundTripper, target string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Transport: rt, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func TestCAFileIsAddedAndPickedUpWhileRunning(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	box := newMachine()
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: dialTo(srv)})

	_, err := get(t, rt, "https://example.com/")
	if err == nil {
		t.Fatal("an unknown certificate authority must be rejected")
	}
	if advice := Explain(err); !strings.Contains(advice, "certificate store") {
		t.Errorf("advice = %q", advice)
	}

	box.set("REQUESTS_CA_BUNDLE", caFile)
	box.advance(3 * time.Second) // too soon for a routine check: the failure forces one
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Fatalf("after the CA file appeared: %q, %v", got, err)
	}
	if _, err := get(t, rt, "https://wrong.example.org/"); err == nil {
		t.Fatal("a certificate for another name must still be rejected")
	}
}

// On Linux the system store is a set of files. A CA that is removed from them
// stops being trusted while the server runs, though Go's own copy still has it.
func TestRemovedSystemCAIsNoLongerTrusted(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	removed, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	atStartup := x509.NewCertPool()
	atStartup.AppendCertsFromPEM(removed)
	box := newMachine()
	m := New(Options{
		Getenv:    func(string) string { return "" },
		Now:       func() time.Time { box.mu.Lock(); defer box.mu.Unlock(); return box.now },
		BaseRoots: atStartup,
		SystemCA:  func() []string { return []string{caFile} },
	})
	rt := NewTransport(TransportOptions{Manager: m, Dial: dialTo(srv)})
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Fatalf("with the CA in the system store: %q, %v", got, err)
	}
	if info := m.Status().ExtraCAFiles; len(info) != 0 {
		t.Errorf("system files reported as extra CA files: %v", info)
	}

	// IT replaces the store: the old CA is gone, another one is there.
	if err := os.WriteFile(caFile, anotherCA(t), 0o600); err != nil {
		t.Fatal(err)
	}
	box.advance(checkEvery + time.Second)
	rt.CloseIdleConnections()
	if _, err := get(t, rt, "https://example.com/"); err == nil {
		t.Fatal("a CA removed from the system store is still trusted")
	}
}

// The last system bundle goes away with nothing in its place. The copy of the
// store taken at startup, which still holds the CA, is not used again.
func TestRemovedSystemBundleIsNoLongerTrusted(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	removed, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	atStartup := x509.NewCertPool()
	atStartup.AppendCertsFromPEM(removed)
	box := newMachine()
	m := New(Options{
		Getenv:    func(string) string { return "" },
		Now:       func() time.Time { box.mu.Lock(); defer box.mu.Unlock(); return box.now },
		BaseRoots: atStartup,
		SystemCA:  func() []string { return []string{caFile} },
	})
	rt := NewTransport(TransportOptions{Manager: m, Dial: dialTo(srv)})
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Fatalf("with the CA in the system store: %q, %v", got, err)
	}
	if err := os.Remove(caFile); err != nil {
		t.Fatal(err)
	}
	box.advance(checkEvery + time.Second)
	rt.CloseIdleConnections()
	if _, err := get(t, rt, "https://example.com/"); err == nil {
		t.Fatal("a CA whose bundle was removed is still trusted")
	}
}

// A bundle swapped for another of the same size, with its time kept, is read
// as the change it is: the CA that left it is no longer trusted.
func TestSwappedBundleOfTheSameSizeIsReadAgain(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	trusted, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	other := anotherCA(t)
	// Both padded to one length: blank lines after a PEM block change nothing.
	size := max(len(trusted), len(other))
	pad := func(pem []byte) []byte {
		return append(append([]byte{}, pem...), bytes.Repeat([]byte("\n"), size-len(pem))...)
	}
	if err := os.WriteFile(caFile, pad(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(caFile)
	if err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	m := New(Options{
		Getenv:    func(string) string { return "" },
		Now:       func() time.Time { box.mu.Lock(); defer box.mu.Unlock(); return box.now },
		BaseRoots: x509.NewCertPool(),
		SystemCA:  func() []string { return []string{caFile} },
	})
	rt := NewTransport(TransportOptions{Manager: m, Dial: dialTo(srv)})
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Fatalf("with the CA in the bundle: %q, %v", got, err)
	}
	if err := os.WriteFile(caFile, pad(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(caFile, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(caFile); err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the swapped bundle should keep its size and time: %v", err)
	}
	box.advance(checkEvery + time.Second)
	rt.CloseIdleConnections()
	if _, err := get(t, rt, "https://example.com/"); err == nil {
		t.Fatal("a CA that was swapped out of the bundle is still trusted")
	}
}

// The browser signs in to a proxy only where that proxy is the first route. A
// proxy the script names after DIRECT is not one the page would use.
func TestRoutesThroughMeansTheFirstRoute(t *testing.T) {
	t.Parallel()
	pac, err := compilePAC(`function FindProxyForURL(u, h) {
		if (h == "direct-first.test") return "DIRECT; PROXY corp:3128";
		if (h == "second.test") return "PROXY other:3128; PROXY corp:3128";
		return "PROXY corp:3128; DIRECT";
	}`)
	if err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	m := box.manager()
	s := m.current(t.Context(), checkEvery)
	s.pac = pac
	at := func(host string) bool {
		return m.RoutesThrough(&url.URL{Scheme: "https", Host: host}, "http://corp:3128")
	}
	if !at("site.test") {
		t.Error("the first proxy of the list is not seen as the route")
	}
	if at("direct-first.test") {
		t.Error("a proxy named after DIRECT counts as the route")
	}
	if at("second.test") {
		t.Error("a second proxy counts as the route while the first is in use")
	}
	// A proxy named after DIRECT is not the route, but it may still be used.
	if direct := (&url.URL{Scheme: "https", Host: "direct-first.test"}); m.ProxiedURL(direct) || !m.MayProxy(direct) {
		t.Error("a proxy named after DIRECT: want not first, but among the routes")
	}
	if m.MayProxy(&url.URL{Scheme: "https", Host: "localhost"}) {
		t.Error("a local address has a proxy among its routes")
	}
	// With the first one marked unreachable, the second is what requests use.
	s.dead.Store("http://other:3128", box.now.Add(deadProxyFor))
	if !at("second.test") {
		t.Error("the second proxy is not the route though the first is skipped")
	}
}

// HTTP_PROXY and HTTPS_PROXY can differ, and one of them can be unset. The
// browser gets the same routes as the server's own requests.
func TestBrowserProxyKeepsEachSchemesProxy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ plain, secure, want string }{
		{"", "", ""},
		{"http://p:1", "http://p:1", "http://p:1"},
		{"", "http://s:2", "https=http://s:2"},
		{"http://p:1", "", "http=http://p:1"},
		{"http://p:1", "http://user:pw@s:2", "http=http://p:1;https=http://s:2"},
		{"socks5h://p:1", "socks5h://p:1", "socks5://p:1"},
	} {
		box := newMachine()
		box.set("HTTP_PROXY", c.plain)
		box.set("HTTPS_PROXY", c.secure)
		if got, _ := box.manager().BrowserProxy(); got != c.want {
			t.Errorf("HTTP_PROXY=%q HTTPS_PROXY=%q: %q, want %q", c.plain, c.secure, got, c.want)
		}
	}
}

// The first reading of the settings can take a while (a slow PAC server). A
// request whose own time runs out meanwhile returns, and the reading goes on
// for everyone else.
func TestFirstReadingDoesNotHoldACallerPastItsDeadline(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	m := New(Options{
		Getenv:    func(string) string { return "" },
		System:    func(context.Context) SystemProxy { <-release; return SystemProxy{} },
		BaseRoots: x509.NewCertPool(),
	})
	for range 2 { // the caller that starts the reading, and one that joins it
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		start := time.Now()
		s := m.current(ctx, checkEvery)
		cancel()
		if s == nil || time.Since(start) > 2*time.Second {
			t.Fatalf("a caller out of time waited %s for the first reading (settings %v)", time.Since(start), s)
		}
	}
	close(release)
	if s := m.current(t.Context(), checkEvery); s == nil || m.Generation() != 0 {
		t.Fatal("the reading did not finish for later callers")
	}
}

// A request that a check refuses still has its body closed, as every
// RoundTripper must.
func TestRefusedRequestBodyIsClosed(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused by policy")
	box := newMachine()
	box.set("HTTPS_PROXY", "http://127.0.0.1:9")
	for name, opts := range map[string]TransportOptions{
		"before any route": {Manager: box.manager(), Check: func(context.Context, *url.URL) error { return refused }},
		"before the proxy": {Manager: box.manager(), CheckProxied: func(context.Context, *url.URL) error { return refused }},
	} {
		body := &closeCounter{Reader: strings.NewReader("data")}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com/", body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := NewTransport(opts).RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, refused) {
			t.Errorf("%s: %v, want the refusal", name, err)
		}
		if body.closed != 1 {
			t.Errorf("%s: the body was closed %d times, want once", name, body.closed)
		}
	}
}

type closeCounter struct {
	io.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

// A proxy's refusal that arrives only as text is explained like a typed one.
func TestExplainReadsAProxyRefusalFromText(t *testing.T) {
	t.Parallel()
	typed := &ProxyError{Proxy: "corp:3128", Status: http.StatusForbidden}
	asText := errors.New("browser: " + typed.Error())
	if Explain(asText) == "" || Explain(asText) != Explain(typed) {
		t.Errorf("text %q explained as %q, typed as %q", asText, Explain(asText), Explain(typed))
	}
}

// anotherCA is a certificate authority that signed nothing, in PEM.
func anotherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "another test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestProxyFollowsSettingsChanges(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	first, second := proxyServer(t, "first", srv), proxyServer(t, "second", srv)
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	box.set("HTTP_PROXY", first.URL)
	box.set("HTTPS_PROXY", first.URL)
	m := box.manager()
	rt := NewTransport(TransportOptions{Manager: m, Dial: dialTo(srv)})

	if got, err := get(t, rt, "http://site.test/"); got != "first" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Fatalf("through CONNECT: %q, %v", got, err)
	}
	before := m.Generation()
	box.set("HTTP_PROXY", second.URL)
	box.advance(checkEvery)
	if got, err := get(t, rt, "http://site.test/"); got != "second" {
		t.Fatalf("after the change: %q, %v", got, err)
	}
	if m.Generation() == before {
		t.Error("generation did not move")
	}
}

func TestNetworkChangeMovesGeneration(t *testing.T) {
	t.Parallel()
	box := newMachine()
	m := box.manager()
	before := m.Generation()
	box.addrs = "utun4=10.9.0.2/32"
	box.advance(checkEvery)
	if m.Generation() != before+1 {
		t.Errorf("generation = %d, want %d", m.Generation(), before+1)
	}
}

func TestUnreachableProxyFallsBackToDirect(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	box.set("HTTPS_PROXY", "http://127.0.0.1:1")
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: dialTo(srv)})
	for i := range 2 { // the second time the dead proxy is skipped
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com/", strings.NewReader("q"))
		resp, err := (&http.Client{Transport: rt}).Do(req)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		_ = resp.Body.Close()
	}
}

func TestProxyRefusalIsNotBypassed(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]string{
		http.StatusProxyAuthRequired: "sign-in",
		http.StatusForbidden:         "blocked",
	} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		box := newMachine()
		box.set("HTTPS_PROXY", proxy.URL)
		direct := false
		rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: func(context.Context, string, string) (net.Conn, error) {
			direct = true
			return nil, errors.New("no")
		}})
		_, err := get(t, rt, "https://example.com/")
		if advice := Explain(err); !strings.Contains(advice, want) {
			t.Errorf("HTTP %d: err %v, advice %q", status, err, advice)
		}
		if direct {
			t.Errorf("HTTP %d: went around a proxy that answered", status)
		}
		proxy.Close()
	}
}

func TestProxiedRequestsAreChecked(t *testing.T) {
	t.Parallel()
	srv, _ := origin(t)
	box := newMachine()
	box.set("HTTP_PROXY", proxyServer(t, "proxy", srv).URL)
	denied := errors.New("denied")
	rt := NewTransport(TransportOptions{Manager: box.manager(), CheckProxied: func(context.Context, *url.URL) error { return denied }})
	if _, err := get(t, rt, "http://site.test/"); !errors.Is(err, denied) {
		t.Fatalf("err = %v", err)
	}
}

func TestProxiesFor(t *testing.T) {
	t.Parallel()
	proxy := parseProxy("proxy.corp:8080")
	s := &state{system: SystemProxy{HTTP: proxy, HTTPS: proxy, ExcludeSimple: true,
		Exceptions: []string{"*.local", "169.254/16", ".intranet.corp", "203.0.113.0/24"}}}
	for target, proxied := range map[string]bool{
		"https://example.com/":      true,
		"http://example.com/":       true,
		"https://printer.local/":    false,
		"https://a.intranet.corp/":  false,
		"https://intranet.corp/":    false,
		"https://203.0.113.9/":      false,
		"https://wiki/":             false,
		"https://localhost:8080/":   false,
		"https://127.0.0.1/":        false,
		"https://10.1.2.3/":         false,
		"https://169.254.169.254/":  false,
		"https://notintranet.corp/": true,
		"http://searxng:8080/":      false,
		"https://nas.home.arpa/":    false,
	} {
		u, _ := url.Parse(target)
		got := s.proxiesFor(u)
		if (got[0] != nil) != proxied || got[len(got)-1] != nil {
			t.Errorf("%s: %v, want proxied=%v ending in direct", target, got, proxied)
		}
	}
}

func TestParseScutil(t *testing.T) {
	t.Parallel()
	got := parseScutil(`<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  ExcludeSimpleHostnames : 1
  HTTPEnable : 1
  HTTPPort : 8080
  HTTPProxy : proxy.corp
  HTTPSEnable : 0
  HTTPSPort : 8443
  HTTPSProxy : other.corp
  ProxyAutoConfigEnable : 1
  ProxyAutoConfigURLString : https://pac.corp/proxy.pac
}`)
	if got.HTTP.String() != "http://proxy.corp:8080" || got.HTTPS != nil || !got.ExcludeSimple ||
		got.PACURL != "https://pac.corp/proxy.pac" || !reflect.DeepEqual(got.Exceptions, []string{"*.local", "169.254/16"}) {
		t.Errorf("got %+v", got)
	}
}

func TestParseWindowsRegistry(t *testing.T) {
	t.Parallel()
	got := parseWindowsRegistry("\r\nHKEY_CURRENT_USER\\...\\Internet Settings\r\n" +
		"    ProxyEnable    REG_DWORD    0x1\r\n" +
		"    ProxyServer    REG_SZ    http=a.corp:80;https=b.corp:443\r\n" +
		"    ProxyOverride    REG_SZ    *.corp;<local>\r\n" +
		"    AutoConfigURL    REG_SZ    http://pac.corp/wpad.dat\r\n")
	if got.HTTP.Host != "a.corp:80" || got.HTTPS.Host != "b.corp:443" || got.PACURL != "http://pac.corp/wpad.dat" ||
		!reflect.DeepEqual(got.Exceptions, []string{"*.corp", "<local>"}) {
		t.Errorf("got %+v", got)
	}
	if off := parseWindowsRegistry("    ProxyEnable    REG_DWORD    0x0\r\n    ProxyServer    REG_SZ    a:1\r\n"); off.HTTP != nil {
		t.Errorf("disabled proxy was used: %+v", off)
	}
}

func TestPAC(t *testing.T) {
	t.Parallel()
	script := `function FindProxyForURL(url, host) {
		if (url.indexOf('secret') >= 0) return "PROXY leaked:1";
		if (dnsDomainIs(host, ".corp") || shExpMatch(host, "*.sdm.network")) return "DIRECT";
		if (isInNet(host, "203.0.113.0", "255.255.255.0")) return "SOCKS5 socks.corp:1080";
		return "PROXY a.corp:8080; DIRECT";
	}`
	file := filepath.Join(t.TempDir(), "proxy.pac")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	box.system.PACURL = "file://" + filepath.ToSlash(file)
	s := box.manager().current(context.Background(), 0)
	for target, want := range map[string]string{
		"https://example.com/secret?q=secret": "http://a.corp:8080 direct",
		"https://wiki.corp/":                  "direct",
		"https://169.254.169.25４../":          "direct",
		"https://x.sdm.network/":              "direct",
		"https://203.0.113.7/":                "socks5://socks.corp:1080 direct",
	} {
		u, _ := url.Parse(target)
		var got []string
		for _, p := range s.proxiesFor(u) {
			if p == nil {
				got = append(got, "direct")
				continue
			}
			got = append(got, p.String())
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s = %v, want %s", target, got, want)
		}
	}
}

// A script cannot make this process read a file: a source map it names is
// never loaded, for the script and for code it evaluates.
func TestPACScriptCannotNameAFileToRead(t *testing.T) {
	t.Parallel()
	mapFile := filepath.Join(t.TempDir(), "pac.map")
	// Maps every line of the script to a source with a name of its own, so a
	// map that was read shows in the position an error reports.
	lines := strings.Count(pacHelpers, "\n") + 8
	sourceMap := `{"version":3,"file":"proxy.pac","sources":["read-from-disk.js"],"names":[],"mappings":"AAAA` +
		strings.Repeat(";AACA", lines) + `"}`
	if err := os.WriteFile(mapFile, []byte(sourceMap), 0o600); err != nil {
		t.Fatal(err)
	}
	comment := "//# sourceMappingURL=file://" + filepath.ToSlash(mapFile)
	for name, script := range map[string]string{
		"the script": "function FindProxyForURL(u, h) { throw new Error('boom'); }\n" + comment,
		"evaluated code": `function FindProxyForURL(u, h) { return eval("(function () {\n throw new Error('boom');\n })();\n` +
			comment + `"); }`,
	} {
		p, err := compilePAC(script)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, err = p.evaluate("http://example.com/", "example.com")
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("%s: %v, want the script's own error", name, err)
		}
		if strings.Contains(err.Error(), "read-from-disk.js") {
			t.Errorf("%s: the source map file was read: %v", name, err)
		}
	}
}

func TestPACFailures(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{
		"syntax":       "function (",
		"no entry":     "var a = 1;",
		"endless":      "while (true) {}",
		"deep stack":   "function f(){f()} f()",
		"endless load": "function FindProxyForURL(){} for(;;){}",
	} {
		if _, err := compilePAC(script); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
	box := newMachine()
	box.system.PACURL = "http://127.0.0.1:1/proxy.pac"
	if got := box.manager().Status().Proxy; got != "none" {
		t.Errorf("unreachable PAC: %s", got)
	}
}

func TestSyntheticDNS(t *testing.T) {
	t.Parallel()
	for answer, want := range map[string]bool{"198.18.0.7": true, "93.184.216.34": false} {
		m := New(Options{LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP(answer)}}, nil
		}})
		if got := m.SyntheticDNS(context.Background()); got != want {
			t.Errorf("%s: %v", answer, got)
		}
	}
}

func TestSystemRootsKeepsEnvironment(t *testing.T) {
	t.Setenv("SSL_CERT_FILE", "/nonexistent/bundle.pem")
	systemRoots()
	if os.Getenv("SSL_CERT_FILE") != "/nonexistent/bundle.pem" {
		t.Error("SSL_CERT_FILE was not restored")
	}
}

// A cloned base that already offers HTTP/2 must be able to speak it.
func TestHTTP2(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: dialTo(srv), Base: &http.Transport{MaxIdleConns: 1}})
	if got, err := get(t, rt, "https://example.com/"); got != "HTTP/2.0" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestCanonicalHost(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Example.COM.":                  "example.com",
		"169.254.169.25\uff14":          "169.254.169.254",
		"10\u30020\u30020\u30025":       "10.0.0.5",
		"metadata.google.\uff49nternal": "metadata.google.internal",
		"169.254.169.254..":             "169.254.169.254",
		"::1":                           "::1",
		"a..b":                          "",
		".hidden":                       "",
	} {
		if got, ok := CanonicalHost(in); got != want || ok != (want != "") {
			t.Errorf("%q = %q, %v; want %q", in, got, ok, want)
		}
	}
}

// A request whose direct attempt may have arrived is never sent again.
func TestNoReplayAfterDirectAttempt(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	var box *machine
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		box.set("NO_PROXY", "changed.example") // settings move while it is in flight
		box.advance(3 * time.Second)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer srv.Close()
	box = newMachine()
	box.set("HTTP_PROXY", "http://127.0.0.1:1")
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: dialTo(srv)})
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://site.test/", strings.NewReader("q"))
	if resp, err := (&http.Client{Transport: rt}).Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected the dropped connection to fail")
	}
	if posts.Load() != 1 {
		t.Fatalf("POST sent %d times", posts.Load())
	}
}

func TestPACSlowFailureKeepsProxy(t *testing.T) {
	t.Parallel()
	p, err := compilePAC(`function FindProxyForURL(u, h) {
		if (h === "bad.example") { while (true) {} }
		if (h === "object.example") return {toString: function () { throw 1; }};
		if (h === "either.example") return "DIRECT; PROXY corp:8080";
		return "PROXY corp:8080";
	}`)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(host string) []*url.URL {
		u, _ := url.Parse("https://" + host + "/")
		return p.proxiesFor(u)
	}
	ask("good.example")
	slow := make(chan []*url.URL, 1)
	go func() { slow <- ask("bad.example") }()
	start := time.Now()
	ask("other.example")
	if d := time.Since(start); d > time.Second {
		t.Errorf("an unrelated request waited %s", d)
	}
	// The latest answer that named a proxy put DIRECT first, for its own
	// address. A failure for another address gets the proxy alone.
	ask("either.example")
	for _, got := range [][]*url.URL{<-slow, ask("object.example")} {
		if len(got) != 1 || got[0] == nil || got[0].Host != "corp:8080" {
			t.Errorf("a failed script did not keep the proxy alone: %v", got)
		}
	}
}

func TestSlowPACServerDoesNotStallCallers(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fetches.Add(1) > 1 {
			<-release
		}
		_, _ = io.WriteString(w, `function FindProxyForURL() { return "DIRECT"; }`)
	}))
	defer srv.Close()
	defer close(release)
	box := newMachine()
	box.system.PACURL = srv.URL
	m := box.manager()
	m.Generation()
	box.advance(pacMaxAge)
	go m.Generation() // this one fetches again, slowly
	for fetches.Load() < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	m.Generation()
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %s for another caller's fetch", d)
	}
}

func TestPACIsRefetchedOnlyWhenOld(t *testing.T) {
	t.Parallel()
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_, _ = io.WriteString(w, "// caf\xe9\nfunction FindProxyForURL() { return \"DIRECT\"; }")
	}))
	defer srv.Close()
	box := newMachine()
	box.system.PACURL = srv.URL
	m := box.manager()
	for range 40 { // twenty minutes
		if got := m.Status().Proxy; got != "auto-config (PAC)" {
			t.Fatalf("proxy = %s", got)
		}
		box.advance(checkEvery)
	}
	if n := fetches.Load(); n != 4 {
		t.Errorf("fetched %d times, want 4", n)
	}
}

func TestProxyAddressStaysOutOfErrors(t *testing.T) {
	t.Parallel()
	proxy := httptest.NewServer(http.NotFoundHandler())
	addr := proxy.Listener.Addr().String()
	proxy.Close()
	for _, scheme := range []string{"http://", "socks5://"} {
		box := newMachine()
		box.set("HTTPS_PROXY", scheme+addr)
		rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("blocked by the firewall")
		}})
		for range 2 {
			if _, err := get(t, rt, "https://example.com/"); err == nil || strings.Contains(err.Error(), addr) {
				t.Errorf("%s: %v", scheme, err)
			}
		}
	}
}

func TestPACFailureIsNotRemembered(t *testing.T) {
	t.Parallel()
	p, err := compilePAC(`function FindProxyForURL() { throw 1; }`)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://example.com/")
	p.proxiesFor(u)
	if len(p.cache) != 0 {
		t.Fatalf("a failed answer was cached: %v", p.cache)
	}
}

func TestBrowserBypassAndFilePaths(t *testing.T) {
	t.Parallel()
	got := browserBypass("corp.com, .lab.example")
	if !strings.HasPrefix(got, "<local>;10.0.0.0/8;") || !strings.Contains(got, ";*.internal;") ||
		!strings.HasSuffix(got, ";corp.com;*.corp.com;*.lab.example") {
		t.Errorf("bypass = %s", got)
	}
	for raw, want := range map[string]string{
		"file:///C:/proxy.pac":   "C:/proxy.pac",
		"file://C:/proxy.pac":    "C:/proxy.pac",
		"file://server/share/p":  `\\server\share\p`,
		"file://localhost/x.pac": "/x.pac",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := filePath(u, "windows"); got != want {
			t.Errorf("%s = %s, want %s", raw, got, want)
		}
	}
}

// NO_PROXY is what every other tool on the machine reads, so it also holds for
// a proxy that comes from the OS settings or a PAC script.
func TestNoProxyAppliesToSystemProxyAndPAC(t *testing.T) {
	t.Parallel()
	proxy := parseProxy("proxy.corp:8080")
	pac, err := compilePAC(`function FindProxyForURL(url, host) { return "PROXY pac.corp:3128"; }`)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*state{
		"system": {system: SystemProxy{HTTP: proxy, HTTPS: proxy}, env: envProxy{noProxy: ".corp.example,10.0.0.0/8"}},
		"pac":    {pac: pac, env: envProxy{noProxy: ".corp.example,10.0.0.0/8"}},
	} {
		for target, proxied := range map[string]bool{
			"https://wiki.corp.example/": false,
			"https://example.com/":       true,
		} {
			u, _ := url.Parse(target)
			if got := s.proxiesFor(u); (got[0] != nil) != proxied {
				t.Errorf("%s %s: %v, want proxied=%v", name, target, got, proxied)
			}
		}
	}
}

// Unchanged CA files are not parsed again on each settings check.
func TestUnchangedCAFilesKeepTheirPool(t *testing.T) {
	t.Parallel()
	_, caFile := origin(t)
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	m := box.manager()
	first := m.RootCAs()
	box.advance(time.Minute)
	if again := m.RootCAs(); again != first {
		t.Error("the pool was rebuilt although no file changed")
	}
	data, _ := os.ReadFile(caFile)
	if err := os.WriteFile(caFile, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	box.advance(time.Minute)
	if m.RootCAs() == first {
		t.Error("a changed file did not rebuild the pool")
	}
}

// firewalled refuses every direct connection, as a network that only lets the
// proxy out does.
func firewalled(context.Context, string, string) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("firewalled")}
}

func TestProxyThatComesBackIsUsedAtOnce(t *testing.T) {
	srv, _ := origin(t)
	p := proxyServer(t, "proxy", srv)
	addr := p.Listener.Addr().String()
	box := newMachine()
	box.set("HTTP_PROXY", p.URL)
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: firewalled})
	if got, err := get(t, rt, "http://site.test/"); err != nil || got != "proxy" {
		t.Fatalf("got %q, %v", got, err)
	}
	p.Close()
	if _, err := get(t, rt, "http://site.test/"); err == nil {
		t.Fatal("request succeeded with the proxy down")
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on the proxy's address again: %v", err)
	}
	back := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "proxy")
	})}
	go func() { _ = back.Serve(ln) }()
	defer func() { _ = back.Close() }()
	// No time has passed: the proxy is still marked as down.
	if got, err := get(t, rt, "http://site.test/"); err != nil || got != "proxy" {
		t.Fatalf("after the proxy came back: got %q, %v", got, err)
	}
}

func TestFailureRefetchesAnOldPAC(t *testing.T) {
	srv, _ := origin(t)
	a, b := proxyServer(t, "A", srv), proxyServer(t, "B", srv)
	var script atomic.Value
	name := func(p *httptest.Server) {
		script.Store(`function FindProxyForURL(){return "PROXY ` + p.Listener.Addr().String() + `"}`)
	}
	name(a)
	pac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, script.Load().(string))
	}))
	defer pac.Close()
	box := newMachine()
	box.system.PACURL = pac.URL
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: firewalled})
	if got, err := get(t, rt, "http://site.test/"); err != nil || got != "A" {
		t.Fatalf("got %q, %v", got, err)
	}
	name(b) // the proxy moved
	a.Close()
	box.advance(checkEvery + time.Second)
	if got, err := get(t, rt, "http://site.test/"); err != nil || got != "B" {
		t.Fatalf("after the script changed: got %q, %v", got, err)
	}
}

func TestUnreachablePACIsNotFetchedOnEveryFailure(t *testing.T) {
	var fetches atomic.Int32
	pac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer pac.Close()
	box := newMachine()
	box.system.PACURL = pac.URL
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: firewalled})
	for range 5 {
		_, _ = get(t, rt, "http://dead-link.test/")
		box.advance(forceEvery + time.Second)
	}
	if n := fetches.Load(); n != 1 {
		t.Errorf("script fetched %d times within %s, want 1", n, 5*(forceEvery+time.Second))
	}
	box.advance(checkEvery)
	_, _ = get(t, rt, "http://dead-link.test/")
	if n := fetches.Load(); n != 2 {
		t.Errorf("script fetched %d times, want a second try after %s", n, checkEvery)
	}
}

func TestSyntheticDNSAsksAgainAfterAFailedLookup(t *testing.T) {
	var calls atomic.Int32
	box := newMachine()
	m := New(Options{
		Now: func() time.Time { box.mu.Lock(); defer box.mu.Unlock(); return box.now },
		LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("DNS is not up yet")
			}
			return []net.IPAddr{{IP: net.ParseIP("198.18.0.5")}}, nil
		},
	})
	if m.SyntheticDNS(t.Context()) {
		t.Fatal("a failed lookup counted as a stand-in answer")
	}
	if m.SyntheticDNS(t.Context()); calls.Load() != 1 {
		t.Errorf("lookup repeated at once: %d calls", calls.Load())
	}
	box.advance(forceEvery)
	if !m.SyntheticDNS(t.Context()) {
		t.Error("stand-in DNS not seen once lookups worked")
	}
	if m.SyntheticDNS(t.Context()); calls.Load() != 2 {
		t.Errorf("an answered lookup was repeated: %d calls", calls.Load())
	}
}

func TestPACAnswersExpireAndIgnoreDefaultPorts(t *testing.T) {
	p, err := compilePAC(`function FindProxyForURL(u, h) {
		return shExpMatch(u, "https://*.corp.example/*") ? "DIRECT" : "PROXY out:8080" }`)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(host string) string {
		out := p.proxiesFor(&url.URL{Scheme: "https", Host: host})
		if out[0] == nil {
			return "DIRECT"
		}
		return out[0].Host
	}
	// The browser tier asks with the port, the HTTP tiers without.
	if got := ask("a.corp.example:443"); got != "DIRECT" {
		t.Errorf("with the default port: %s, want DIRECT", got)
	}
	if got := ask("a.corp.example:8443"); got == "DIRECT" {
		t.Error("another port must stay in the URL the script sees")
	}
	first := ask("site.test")
	if again := ask("site.test"); again != first {
		t.Errorf("answer not reused: %s then %s", first, again)
	}
	p.mu.Lock()
	p.cachedAt = p.cachedAt.Add(-pacAnswerAge - time.Second)
	p.mu.Unlock()
	ask("other.test")
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cache) != 1 {
		t.Errorf("%d answers kept after %s, want only the new one", len(p.cache), pacAnswerAge)
	}
}

func TestParseScutilIgnoresPerInterfaceSettings(t *testing.T) {
	p := parseScutil(`<dictionary> {
  ExceptionsList : <array> {
    0 : *.corp.example
  }
  HTTPSEnable : 1
  HTTPSPort : 8080
  HTTPSProxy : vpn-proxy.example
  __SCOPED__ : <dictionary> {
    en0 : <dictionary> {
      ExceptionsList : <array> {
        0 : *.home.example
      }
      HTTPSEnable : 0
      HTTPSPort : 3128
      HTTPSProxy : wifi-proxy.example
    }
  }
}`)
	if p.HTTPS == nil || p.HTTPS.Host != "vpn-proxy.example:8080" {
		t.Errorf("HTTPS proxy = %v, want vpn-proxy.example:8080", p.HTTPS)
	}
	if len(p.Exceptions) != 1 || p.Exceptions[0] != "*.corp.example" {
		t.Errorf("exceptions = %v, want only the global list", p.Exceptions)
	}
}

func TestUnresolvedNameCountsAsNeverSent(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "http://site.test/", Err: &net.DNSError{Err: "no such host", Name: "site.test", IsNotFound: true}}
	if !neverSent(err) {
		t.Error("a DNS failure must trigger a settings re-check")
	}
}

// freezer relays to one address and can go silent on the connections it
// already has, as a firewall does after sleep.
type freezer struct {
	ln     net.Listener
	frozen atomic.Bool
	opened atomic.Int32
}

func newFreezer(t *testing.T, to string) *freezer {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &freezer{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", to)
			if err != nil {
				_ = c.Close()
				return
			}
			f.opened.Add(1)
			before := !f.frozen.Load() // only connections open before the freeze go silent
			pipe := func(dst, src net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						_ = dst.Close()
						return
					}
					if !before || !f.frozen.Load() {
						_, _ = dst.Write(buf[:n])
					}
				}
			}
			go pipe(s, c)
			go pipe(c, s)
		}
	}()
	return f
}

func TestSilentHTTP2ConnectionIsReplaced(t *testing.T) {
	defer func(a, w time.Duration) { h2PingAfter, h2PingWait = a, w }(h2PingAfter, h2PingWait)
	h2PingAfter, h2PingWait = 200*time.Millisecond, 200*time.Millisecond

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.Proto)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	f := newFreezer(t, srv.Listener.Addr().String())
	roots := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	rt := NewTransport(TransportOptions{
		// No environment: a proxy variable on the runner would take the
		// request away from the fixture.
		Manager: New(Options{Getenv: func(string) string { return "" }}),
		Base:    &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, f.ln.Addr().String())
		},
	})
	client := &http.Client{Transport: rt, Timeout: time.Second}
	do := func() string {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return ""
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := do(); got != "HTTP/2.0" {
		t.Fatalf("first request: %q, want HTTP/2.0", got)
	}
	f.frozen.Store(true)
	for range 4 {
		if do() == "HTTP/2.0" {
			if f.opened.Load() < 2 {
				t.Fatal("answered without a new connection")
			}
			return
		}
	}
	t.Fatalf("still failing after 4 requests, %d connection(s) opened", f.opened.Load())
}

// The PAC address can carry a token. It must not reach the log.
func TestPACAddressStaysOutOfErrors(t *testing.T) {
	for _, pacURL := range []string{
		"http://127.0.0.1:9/proxy.pac?token=S3CRET",
		"http://user:S3CRET@127.0.0.1:9/proxy.pac",
		"http://127.0.0.1:9/S3CRET\x7f.pac",
	} {
		_, err := loadPAC(t.Context(), pacURL, nil)
		if err == nil || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("error for %q: %v", pacURL, err)
		}
	}
}

// Errors reach callers who do not own the machine: no address of the proxy or
// of this machine may be in them.
func TestProxyFailureNamesNoAddress(t *testing.T) {
	proxy, _ := url.Parse("http://proxy.corp.example:8080")
	cause := &net.OpError{
		Op: "read", Net: "tcp",
		Source: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 50123},
		Addr:   &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 8080},
		Err:    errors.New("connection reset by peer"),
	}
	msg := (&proxiedError{err: fmt.Errorf("Get \"http://site.test/\": %w", cause), proxy: proxy}).Error()
	for _, leak := range []string{"10.1.2.3", "10.9.8.7", "proxy.corp.example"} {
		if strings.Contains(msg, leak) {
			t.Errorf("%q is in the error: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "connection reset by peer") {
		t.Errorf("the cause is gone: %s", msg)
	}
}

// Off the office network the proxy is dead and direct works. A request that
// then fails (a dead link) must not go back to waiting for the proxy.
func TestDeadProxyIsLeftAloneWhereDirectWorks(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "direct") }))
	defer plain.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	proxyURL := gone.URL
	gone.Close()
	box := newMachine()
	box.set("HTTP_PROXY", proxyURL)
	m := box.manager()
	var failing atomic.Bool
	rt := NewTransport(TransportOptions{Manager: m, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if failing.Load() {
			return firewalled(ctx, network, addr)
		}
		return dialTo(plain)(ctx, network, addr)
	}})
	if got, err := get(t, rt, "http://site.test/"); err != nil || got != "direct" {
		t.Fatalf("got %q, %v", got, err)
	}
	failing.Store(true)
	if _, err := get(t, rt, "http://dead-link.test/"); err == nil {
		t.Fatal("the dead link answered")
	}
	proxy, _ := url.Parse(proxyURL)
	if _, marked := m.current(t.Context(), checkEvery).dead.Load(proxy.String()); !marked {
		t.Error("the dead proxy was tried again for a request that failed directly")
	}
}

// A PAC script may put DIRECT first and a proxy after it. The proxy is used
// when the direct connection cannot be made, and not when the caller's own
// dialer refused the address.
func TestPACRouteAfterAFailedDirect(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	proxy := proxyServer(t, "proxy", srv)
	pacFile := filepath.Join(t.TempDir(), "proxy.pac")
	script := `function FindProxyForURL(u, h) { return "DIRECT; PROXY ` + strings.TrimPrefix(proxy.URL, "http://") + `"; }`
	if err := os.WriteFile(pacFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	box.system = SystemProxy{PACURL: "file://" + filepath.ToSlash(pacFile)}

	noRoute := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}
	}
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: noRoute})
	if got, err := get(t, rt, "https://example.com/"); got != "origin" {
		t.Errorf("https after a failed DIRECT: %q, %v", got, err)
	}
	if got, err := get(t, rt, "http://example.com/"); got != "proxy" {
		t.Errorf("http after a failed DIRECT: %q, %v", got, err)
	}
	conn, err := rt.DialTunnel(t.Context(), "example.com:443")
	if err != nil {
		t.Fatalf("tunnel after a failed DIRECT: %v", err)
	}
	_ = conn.Close()

	refused := errors.New("refused by policy")
	rt = NewTransport(TransportOptions{Manager: box.manager(), Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, refused
	}})
	if _, err := get(t, rt, "http://example.com/"); !errors.Is(err, refused) {
		t.Errorf("a refused address went on to the proxy: %v", err)
	}
	if _, err := rt.DialTunnel(t.Context(), "example.com:443"); !errors.Is(err, refused) {
		t.Errorf("a refused tunnel went on to the proxy: %v", err)
	}
}

// The script names a proxy after DIRECT, and that proxy was marked unreachable
// a moment ago. When going direct fails too, the proxy gets one more try.
func TestSkippedProxyIsRetriedAfterAFailedDirect(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	proxy := proxyServer(t, "proxy", srv)
	pacFile := filepath.Join(t.TempDir(), "proxy.pac")
	script := `function FindProxyForURL(u, h) { return "DIRECT; PROXY ` + strings.TrimPrefix(proxy.URL, "http://") + `"; }`
	if err := os.WriteFile(pacFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	box.system = SystemProxy{PACURL: "file://" + filepath.ToSlash(pacFile)}
	m := box.manager()
	noRoute := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}
	}
	rt := NewTransport(TransportOptions{Manager: m, Dial: noRoute})
	markDead := func() {
		s := m.current(t.Context(), checkEvery)
		via := s.proxiesFor(&url.URL{Scheme: "http", Host: "example.com"})[1]
		s.dead.Store(via.String(), m.opts.Now().Add(deadProxyFor))
	}
	markDead()
	if got, err := get(t, rt, "http://example.com/"); got != "proxy" {
		t.Errorf("request: %q, %v, want the skipped proxy to be tried again", got, err)
	}
	markDead()
	conn, err := rt.DialTunnel(t.Context(), "example.com:443")
	if err != nil {
		t.Fatalf("tunnel: %v, want the skipped proxy to be tried again", err)
	}
	_ = conn.Close()
}

// A script may route plain HTTP by path. A tunnel opened for such a request
// takes the route of that request, not of the host alone.
func TestTunnelTakesTheRouteOfItsRequest(t *testing.T) {
	t.Parallel()
	srv, caFile := origin(t)
	proxy := proxyServer(t, "proxy", srv)
	pacFile := filepath.Join(t.TempDir(), "proxy.pac")
	script := `function FindProxyForURL(u, h) { return u.indexOf("/reports/") > 0 ? "PROXY ` + strings.TrimPrefix(proxy.URL, "http://") + `" : "DIRECT"; }`
	if err := os.WriteFile(pacFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	box := newMachine()
	box.set("SSL_CERT_FILE", caFile)
	box.system = SystemProxy{PACURL: "file://" + filepath.ToSlash(pacFile)}
	direct := errors.New("went direct")
	rt := NewTransport(TransportOptions{Manager: box.manager(), Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, direct
	}})
	conn, err := rt.DialTunnelFor(t.Context(), &url.URL{Scheme: "http", Host: "example.com:80", Path: "/reports/q3"})
	if err != nil {
		t.Fatalf("a tunnel for a request the script sends to the proxy: %v", err)
	}
	_ = conn.Close()
	if _, err := rt.DialTunnelFor(t.Context(), &url.URL{Scheme: "http", Host: "example.com:80", Path: "/home"}); !errors.Is(err, direct) {
		t.Errorf("a tunnel for a request the script sends direct: %v", err)
	}
}

// The OS settings can hold a PAC script and a fixed proxy at once. As in the
// OS itself and in browsers, the script decides.
func TestPACComesBeforeAFixedSystemProxy(t *testing.T) {
	t.Parallel()
	pac, err := compilePAC(`function FindProxyForURL(u, h) { return h == "direct.test" ? "DIRECT" : "PROXY pac.corp:3128"; }`)
	if err != nil {
		t.Fatal(err)
	}
	fixed := parseProxy("fixed.corp:8080")
	s := &state{pac: pac, system: SystemProxy{HTTP: fixed, HTTPS: fixed}}
	if got := s.proxiesFor(&url.URL{Scheme: "https", Host: "site.test"}); got[0] == nil || got[0].Host != "pac.corp:3128" {
		t.Errorf("routes = %v, want the script's proxy first", got)
	}
	if got := s.proxiesFor(&url.URL{Scheme: "https", Host: "direct.test"}); len(got) != 1 || got[0] != nil {
		t.Errorf("routes = %v, want DIRECT as the script says", got)
	}
}

// A settings read that failed says nothing about the settings: the proxy in
// force stays. A read that worked and found none is followed.
func TestFailedSettingsReadKeepsTheProxy(t *testing.T) {
	t.Parallel()
	box := newMachine()
	box.system.HTTPS, _ = url.Parse("http://corp:8080")
	m := box.manager()
	before, gen := m.Status().Proxy, m.Generation()
	if before == "none" {
		t.Fatal("no proxy to begin with")
	}
	for _, step := range []struct {
		system SystemProxy
		kept   bool
	}{{SystemProxy{unread: true}, true}, {SystemProxy{}, false}} {
		box.mu.Lock()
		box.system = step.system
		box.mu.Unlock()
		box.advance(checkEvery + time.Second)
		if got := m.Status().Proxy; (got == before) != step.kept {
			t.Errorf("unread=%v: proxy %q, was %q", step.system.unread, got, before)
		}
		if changed := m.Generation() != gen; changed == step.kept {
			t.Errorf("unread=%v: settings changed = %v", step.system.unread, changed)
		}
	}
}

// The log says why a PAC script could not be loaded in fixed words, so it
// repeats nothing from the script or from an address the server named.
func TestPACLoadFailureIsNamedInFixedWords(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/gone?token=s3cret", http.StatusFound)
		case "/broken":
			_, _ = io.WriteString(w, `function FindProxyForURL( { return "s3cret" }`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	missing := "file://" + filepath.ToSlash(filepath.Join(t.TempDir(), "none.pac"))
	for address, want := range map[string]string{
		srv.URL + "/moved":  "HTTP 404",
		srv.URL + "/broken": "the script does not run",
		missing:             "the file was not found",
		"gopher://pac":      "could not be loaded",
	} {
		_, err := loadPAC(context.Background(), address, nil)
		if err == nil {
			t.Fatalf("%s loaded", address)
		}
		if got := pacLoadFailure(err); got != want {
			t.Errorf("%s: %q, want %q", address, got, want)
		}
	}
}

// One Proxy-Authenticate field can name several sign-in methods.
func TestSignInOffersReadsEveryMethod(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fields  []string
		browser bool
	}{
		"one field, two methods":  {[]string{`Basic realm="corp", Negotiate`}, true},
		"two fields":              {[]string{`Basic realm="corp"`, "NTLM"}, true},
		"a comma inside a realm":  {[]string{`Basic realm="a, Negotiate \" b", charset="UTF-8"`}, false},
		"settings after a method": {[]string{`Digest realm="x", qop="auth", nonce="n", NTLM`}, true},
		"name and password only":  {[]string{`Basic realm="corp"`}, false},
		"nothing offered":         {nil, false},
	} {
		h := http.Header{}
		for _, f := range c.fields {
			h.Add("Proxy-Authenticate", f)
		}
		refusal := &ProxyError{Status: http.StatusProxyAuthRequired, Offers: signInOffers(h)}
		if got := refusal.BrowserSignIn(); got != c.browser {
			t.Errorf("%s: offers %v, browser sign-in = %v", name, refusal.Offers, got)
		}
	}
}

// A PAC address on disk is read only if it is a regular file: a pipe or a
// device could hold the read forever.
func TestPACFileMustBeARegularFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, err := loadPAC(context.Background(), "file://"+filepath.ToSlash(dir), nil)
	if !errors.Is(err, errPACNotAFile) {
		t.Fatalf("a folder as the script: %v", err)
	}
	script := filepath.Join(dir, "proxy.pac")
	if err := os.WriteFile(script, []byte(`function FindProxyForURL() { return "DIRECT"; }`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPAC(context.Background(), "file://"+filepath.ToSlash(script), nil); err != nil {
		t.Fatalf("a regular file: %v", err)
	}
}
