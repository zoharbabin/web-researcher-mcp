package scraper

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

func useNetwork(t *testing.T, opts netenv.Options) {
	t.Helper()
	previous := netenv.SetDefault(netenv.New(opts))
	t.Cleanup(func() { netenv.SetDefault(previous) })
}

// Not parallel: these replace the process-wide network settings.
func TestSSRFRulesHoldThroughAProxy(t *testing.T) {
	var reached atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return proxy.URL
		}
		return ""
	}})
	client := NewSSRFSafeClient(false)
	get := func(target string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}

	// A name only the proxy can resolve is left to the proxy.
	resp, err := get("http://public-name.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	for _, target := range []string{
		"http://127.0.0.1:9/", "http://10.0.0.1/", "http://169.254.169.254/",
		"http://metadata.google.internal/", "http://intranet-host-that-does-not-exist/",
		"http://0177.0.0.1/", "http://public-name.invalid/redirect",
		"http://169.254.169.25４/", "http://metadata.google.ｉnternal/", "http://169.254.169.254../",
		"http://10。0。0。5/",
	} {
		before := reached.Load()
		resp, err := get(target)
		if err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s was fetched", target)
		}
		if !strings.HasSuffix(target, "/redirect") && reached.Load() != before {
			t.Errorf("%s reached the proxy", target)
		}
	}
}

func TestDialTriesEveryAddress(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler()) // listens on 127.0.0.1 only
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	conn, err := ssrfDial(true)(context.Background(), "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if _, err := ssrfDial(false)(context.Background(), "tcp", net.JoinHostPort("localhost", port)); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("err = %v", err)
	}
}

func TestStandInAddresses(t *testing.T) {
	useNetwork(t, netenv.Options{LookupIP: func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("198.18.0.1")}}, nil
	}})
	ctx := context.Background()
	ip := net.ParseIP("198.18.4.4")
	for _, name := range []string{"router.lan", "wiki.internal", "intranet", "198.18.1", "3323068417"} {
		if isStandInIP(ctx, name, ip) {
			t.Errorf("%s accepted as a public name", name)
		}
	}
	if !isStandInIP(ctx, "site.example", ip) {
		t.Error("stand-in answer for a public name was refused")
	}
	if isStandInIP(ctx, "198.18.4.4", ip) {
		t.Error("an address written in the URL must stay blocked")
	}
	if isStandInIP(ctx, "site.example", net.ParseIP("10.0.0.1")) {
		t.Error("private address accepted")
	}
}

// On some networks only the proxy resolves public names, and the local DNS
// never answers. A request through the proxy must not wait for it every time.
func TestProxiedRequestsWaitForDNSOnlyOnce(t *testing.T) {
	var queries atomic.Int32
	pc, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
			queries.Add(1) // and no answer
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		// Its own resolver: a lookup may outlive the test that swaps the default one.
		return (&net.Dialer{Resolver: &net.Resolver{}}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = old; _ = pc.Close() })
	unanswered = &quietNames{until: map[string]time.Time{}}

	start := time.Now()
	if err := checkTarget(context.Background(), "site.example.org", false, true); err != nil {
		t.Fatalf("first check: %v", err)
	}
	first := time.Since(start)
	asked := queries.Load()
	start = time.Now()
	for range 5 {
		if err := checkTarget(context.Background(), "site.example.org", false, true); err != nil {
			t.Fatalf("later check: %v", err)
		}
	}
	if later := time.Since(start); later > first/2 || queries.Load() != asked {
		t.Errorf("first check took %s, the next five %s with %d more lookups", first, later, queries.Load()-asked)
	}
	// A direct request still gets a real lookup, and its refusal.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := checkTarget(ctx, "site.example.org", false, false); err == nil {
		t.Error("a direct request passed without an address")
	}
}

// testDNS makes this process resolve every name to the address answer gives,
// after the wait it gives.
func testDNS(t *testing.T, answer func(name string) (net.IP, time.Duration)) {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			buf := make([]byte, 1500)
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			end := 12 // the question follows the 12-byte header
			var labels []string
			for end < n && buf[end] != 0 {
				size := int(buf[end])
				if end+1+size > n {
					break
				}
				labels = append(labels, string(buf[end+1:end+1+size]))
				end += size + 1
			}
			end += 5
			if end > n {
				continue
			}
			reply := append([]byte{}, buf[:end]...)
			reply[2], reply[3] = 0x81, 0x80
			copy(reply[6:12], make([]byte, 6))
			ip, wait := answer(strings.Join(labels, "."))
			if binary.BigEndian.Uint16(reply[end-4:]) == 1 { // an A question
				binary.BigEndian.PutUint16(reply[6:], 1)
				reply = append(append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4), ip.To4()...)
			}
			go func() {
				time.Sleep(wait)
				_, _ = pc.WriteTo(reply, from)
			}()
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		// Its own resolver: a lookup may outlive the test that swaps the default one.
		return (&net.Dialer{Resolver: &net.Resolver{}}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	t.Cleanup(func() { net.DefaultResolver = old; _ = pc.Close() })
}

// A private answer that comes late is still used: the name is looked up again
// on the next request, and refused.
func TestSlowDNSAnswerIsStillUsed(t *testing.T) {
	var delay atomic.Int64
	delay.Store(int64(300 * time.Millisecond))
	testDNS(t, func(string) (net.IP, time.Duration) {
		return net.IPv4(10, 0, 0, 5), time.Duration(delay.Load())
	})
	oldWait := dnsWait
	dnsWait = 100 * time.Millisecond
	t.Cleanup(func() { dnsWait = oldWait })
	unanswered = &quietNames{until: map[string]time.Time{}}

	if err := checkTarget(context.Background(), "late.example.org", false, true); err != nil {
		t.Fatalf("a name with no answer yet is left to the proxy, got %v", err)
	}
	time.Sleep(600 * time.Millisecond) // the answer has arrived
	delay.Store(0)
	if err := checkTarget(context.Background(), "late.example.org", false, true); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("after the late private answer, got %v, want a refusal", err)
	}
}

// A PAC script can send one path of a host to the proxy and the rest direct.
// A name that only the proxy resolves is then fine for the first and unknown
// for the second, so the check is made for the URL, not the host alone.
func TestBrowserTargetIsCheckedForItsOwnRoute(t *testing.T) {
	pacFile := filepath.Join(t.TempDir(), "proxy.pac")
	script := `function FindProxyForURL(u, h) {
		if (u.indexOf("/reports/") > 0) return "PROXY 127.0.0.1:9";
		if (u.indexOf("/either/") > 0) return "DIRECT; PROXY 127.0.0.1:9";
		return "DIRECT";
	}`
	if err := os.WriteFile(pacFile, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	useNetwork(t, netenv.Options{
		Getenv: func(string) string { return "" },
		System: func(context.Context) netenv.SystemProxy {
			return netenv.SystemProxy{PACURL: "file://" + filepath.ToSlash(pacFile)}
		},
	})
	// No name gets an answer here in time.
	testDNS(t, func(string) (net.IP, time.Duration) { return net.ParseIP("93.184.216.34"), 10 * time.Second })
	check := func(raw string) error {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return validateURLTarget(ctx, u, false)
	}
	if err := check("http://only-the-proxy.test/reports/q3"); err != nil {
		t.Errorf("a URL the script sends to the proxy: %v", err)
	}
	// Direct first, the proxy second: the name is left for the proxy, but a
	// name no proxy may be asked for is still refused.
	if err := check("http://only-the-proxy.test/either/q3"); err != nil {
		t.Errorf("a URL the script sends to the proxy second: %v", err)
	}
	if err := check("http://intranet/either/q3"); err == nil {
		t.Error("a single-label name passed with the proxy second")
	}
	if err := check("http://only-the-proxy.test/home"); err == nil {
		t.Error("a URL the script sends direct passed though its name does not resolve")
	}
}
