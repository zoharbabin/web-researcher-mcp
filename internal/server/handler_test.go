package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/metrics"
	"github.com/zoharbabin/web-researcher-mcp/internal/ratelimit"
)

// newRealHandler builds the production handler (Server.Handler) with real
// middleware so tests exercise the actual wiring, not a copy of it. mutate may
// adjust the config before the handler is built.
func newRealHandler(t *testing.T, mutate func(*HTTPConfig)) *httptest.Server {
	t.Helper()
	return newRealHandlerFor(t, New(Config{Name: "web-researcher-mcp", Version: "test"}), mutate)
}

// newRealHandlerFor is newRealHandler for a caller-built Server.
func newRealHandlerFor(t *testing.T, srv *Server, mutate func(*HTTPConfig)) *httptest.Server {
	t.Helper()
	cfg := HTTPConfig{
		Version:        "test",
		Auth:           auth.NewMiddleware(config.OAuthConfig{}),
		RateLimiter:    ratelimit.New(config.RateLimitConfig{PerTenant: 1000, Global: 1000, PerIP: 1000, DailyQuota: 100000}),
		Metrics:        metrics.NewCollector(),
		MaxRequestBody: 1 << 20,
		CORSStrict:     true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	ts := httptest.NewServer(srv.Handler(cfg))
	t.Cleanup(ts.Close)
	return ts
}

const discoverBody = `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{` +
	`"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
	`"io.modelcontextprotocol/clientCapabilities":{}}}}`

// reply is a fully read HTTP response, so callers never leak a body.
type reply struct {
	Status int
	Header http.Header
	Body   string
}

// postMCP sends a 2026-07-28 server/discover POST to path without following
// redirects, so a 3xx surfaces as a failure instead of being hidden.
func postMCP(t *testing.T, ts *httptest.Server, path string, hdr map[string]string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+path, bytes.NewBufferString(discoverBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "server/discover")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return reply{Status: resp.StatusCode, Header: resp.Header, Body: string(body)}
}

// The spec wants one endpoint that accepts POST. "/mcp" must answer directly
// (no redirect) and "/mcp/" must keep working for existing client configs.
func TestMCPEndpointAnswersWithoutRedirect(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, nil)

	for _, path := range []string{"/mcp", "/mcp/"} {
		resp := postMCP(t, ts, path, nil)
		if loc := resp.Header.Get("Location"); loc != "" {
			t.Errorf("POST %s redirected to %q", path, loc)
		}
		if resp.Status != http.StatusOK {
			t.Errorf("POST %s: status %d, want 200: %s", path, resp.Status, resp.Body)
			continue
		}
		if !strings.Contains(resp.Body, `"supportedVersions"`) {
			t.Errorf("POST %s: body is not a discover result: %s", path, resp.Body)
		}
	}
}

// Both paths must sit behind the same auth wrapper.
func TestMCPEndpointBothPathsRequireAuthWhenConfigured(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, func(c *HTTPConfig) {
		c.Auth = auth.NewMiddleware(config.OAuthConfig{IssuerURL: "https://issuer.invalid", Audience: "aud"})
	})
	for _, path := range []string{"/mcp", "/mcp/"} {
		if resp := postMCP(t, ts, path, nil); resp.Status != http.StatusUnauthorized {
			t.Errorf("POST %s without a token: status %d, want 401", path, resp.Status)
		}
	}
}

// The spec says an invalid Origin on the MCP endpoint MUST get 403. Requests
// with no Origin (non-browser clients) must keep working.
func TestMCPEndpointOriginValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		allowed []string
		strict  bool
		origin  string // "" = header absent
		want    int
	}{
		{"no origin, strict", nil, true, "", http.StatusOK},
		{"unlisted origin, strict, empty list", nil, true, "https://evil.example", http.StatusForbidden},
		{"unlisted origin, strict, other list", []string{"https://app.example"}, true, "https://evil.example", http.StatusForbidden},
		{"listed origin", []string{"https://app.example"}, true, "https://app.example", http.StatusOK},
		{"wildcard list", []string{"*"}, true, "https://anything.example", http.StatusOK},
		{"opaque null origin, strict", nil, true, "null", http.StatusForbidden},
		{"malformed origin", nil, true, "::not a url::", http.StatusForbidden},
		{"legacy permissive mode allows any origin", nil, false, "https://evil.example", http.StatusOK},
		{"legacy mode with a list still enforces it", []string{"https://app.example"}, false, "https://evil.example", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := newRealHandler(t, func(c *HTTPConfig) {
				c.AllowedOrigins = tc.allowed
				c.CORSStrict = tc.strict
			})
			var hdr map[string]string
			if tc.origin != "" {
				hdr = map[string]string{"Origin": tc.origin}
			}
			for _, path := range []string{"/mcp", "/mcp/"} {
				if got := postMCP(t, ts, path, hdr); got.Status != tc.want {
					t.Errorf("POST %s with Origin %q: status %d, want %d (%s)", path, tc.origin, got.Status, tc.want, got.Body)
				}
			}
		})
	}
}

// A browser calling its own origin sends Origin equal to the request Host.
func TestMCPEndpointAllowsSameOrigin(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, nil)
	host := strings.TrimPrefix(ts.URL, "http://")
	if got := postMCP(t, ts, "/mcp", map[string]string{"Origin": "http://" + host}); got.Status != http.StatusOK {
		t.Errorf("same-origin request: status %d, want 200 (%s)", got.Status, got.Body)
	}
}

// The Origin check applies to the MCP endpoint only. Health probes carry no
// browser traffic and must stay reachable with any Origin.
func TestOriginGuardDoesNotCoverHealth(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, nil)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+"/health/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /health/live with foreign Origin: status %d, want 200", resp.StatusCode)
	}
}

// DNS rebinding: a request that arrives on a loopback address with a
// non-localhost Host header must be refused. The SDK does this by default, so
// this test pins that we never set DisableLocalhostProtection.
func TestMCPEndpointRejectsReboundHost(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, nil)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(discoverBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "rebind.evil.example"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "server/discover")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("rebound Host on loopback: status %d, want 403", resp.StatusCode)
	}
}

func getPath(t *testing.T, ts *httptest.Server, path string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return reply{Status: resp.StatusCode, Header: resp.Header, Body: string(body)}
}

func oauthHandler(t *testing.T) *httptest.Server {
	t.Helper()
	return newRealHandler(t, func(c *HTTPConfig) {
		c.Auth = auth.NewMiddleware(config.OAuthConfig{
			IssuerURL: "https://issuer.invalid",
			Audience:  "https://mcp.example/mcp",
		})
	})
}

// With OAuth on, clients can discover the authorization server without a token.
func TestProtectedResourceMetadataIsPublic(t *testing.T) {
	t.Parallel()
	ts := oauthHandler(t)
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		got := getPath(t, ts, path)
		if got.Status != http.StatusOK {
			t.Errorf("GET %s: status %d, want 200 without a token", path, got.Status)
			continue
		}
		var doc struct {
			Resource string   `json:"resource"`
			Servers  []string `json:"authorization_servers"`
		}
		if err := json.Unmarshal([]byte(got.Body), &doc); err != nil {
			t.Fatalf("GET %s: not JSON: %v", path, err)
		}
		if doc.Resource != "https://mcp.example/mcp" || len(doc.Servers) != 1 || doc.Servers[0] != "https://issuer.invalid" {
			t.Errorf("GET %s: document = %+v", path, doc)
		}
	}
}

// 401 from the real handler points clients at the metadata document.
func TestUnauthorizedMCPRequestCarriesChallenge(t *testing.T) {
	t.Parallel()
	ts := oauthHandler(t)
	got := postMCP(t, ts, "/mcp", nil)
	if got.Status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got.Status)
	}
	want := `resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`
	if h := got.Header.Get("WWW-Authenticate"); !strings.Contains(h, want) {
		t.Errorf("WWW-Authenticate = %q, want it to contain %s", h, want)
	}
}

// We are a resource server. The old stub that pretended to be authorization
// server metadata is gone, in both modes, and no metadata is published at all
// when OAuth is off.
func TestNoFakeAuthorizationServerMetadata(t *testing.T) {
	t.Parallel()
	for name, ts := range map[string]*httptest.Server{"oauth on": oauthHandler(t), "oauth off": newRealHandler(t, nil)} {
		if got := getPath(t, ts, "/.well-known/oauth-authorization-server"); got.Status != http.StatusNotFound {
			t.Errorf("%s: /.well-known/oauth-authorization-server status %d, want 404", name, got.Status)
		}
	}
	if got := getPath(t, newRealHandler(t, nil), "/.well-known/oauth-protected-resource"); got.Status != http.StatusNotFound {
		t.Errorf("oauth off: protected resource metadata status %d, want 404", got.Status)
	}
}

// The spec says servers SHOULD send X-Accel-Buffering: no when they start an SSE
// stream, so nginx-style proxies do not hold progress notifications back.
func TestMCPEndpointDisablesProxyBuffering(t *testing.T) {
	t.Parallel()
	ts := newRealHandler(t, nil)
	for _, path := range []string{"/mcp", "/mcp/"} {
		got := postMCP(t, ts, path, nil)
		if ct := got.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
			t.Fatalf("POST %s: Content-Type %q, this test needs an SSE response", path, ct)
		}
		if v := got.Header.Get("X-Accel-Buffering"); v != "no" {
			t.Errorf("POST %s: X-Accel-Buffering = %q, want no", path, v)
		}
	}
}

// Error replies from the endpoint carry it too (the header is set before auth).
func TestMCPEndpointDisablesProxyBufferingOnErrors(t *testing.T) {
	t.Parallel()
	ts := oauthHandler(t)
	if got := postMCP(t, ts, "/mcp", nil); got.Status != http.StatusUnauthorized || got.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("401 reply: status %d, X-Accel-Buffering %q", got.Status, got.Header.Get("X-Accel-Buffering"))
	}
}

func TestListenAddr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cfg  HTTPConfig
		want string
	}{
		{HTTPConfig{Port: 3000}, ":3000"},
		{HTTPConfig{Port: 3000, BindAddr: "127.0.0.1"}, "127.0.0.1:3000"},
		{HTTPConfig{Port: 8080, BindAddr: "::1"}, "[::1]:8080"},
		{HTTPConfig{Port: 8080, BindAddr: "localhost"}, "localhost:8080"},
	}
	for _, tc := range cases {
		if got := listenAddr(tc.cfg); got != tc.want {
			t.Errorf("listenAddr(%+v) = %q, want %q", tc.cfg, got, tc.want)
		}
	}
}
