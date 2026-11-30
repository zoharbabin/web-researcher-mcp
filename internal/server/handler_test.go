package server

import (
	"bytes"
	"context"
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
	srv := New(Config{Name: "web-researcher-mcp", Version: "test"})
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
