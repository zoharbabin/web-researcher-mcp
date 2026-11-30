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

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/resources"
)

// mcp2026 sends a stateless 2026-07-28 request and returns the decoded
// JSON-RPC response ("result" or "error" object) from the SSE or JSON body.
func mcp2026(t *testing.T, ts *httptest.Server, method, name string, params map[string]any) map[string]any {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
	payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/mcp", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", method)
	if name != "" {
		req.Header.Set("Mcp-Name", name)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := strings.TrimSpace(string(raw))
	for _, line := range strings.Split(body, "\n") {
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			body = strings.TrimSpace(after)
			break
		}
	}
	var msg map[string]any
	if err := json.Unmarshal([]byte(body), &msg); err != nil {
		t.Fatalf("%s: decode %q: %v", method, raw, err)
	}
	if e, ok := msg["error"].(map[string]any); ok {
		return map[string]any{"error": e}
	}
	res, _ := msg["result"].(map[string]any)
	return res
}

func staticResource(uri string) (*mcp.Resource, mcp.ResourceHandler) {
	return &mcp.Resource{URI: uri, Name: uri, MIMEType: "text/plain"},
		func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, Text: "x"}}}, nil
		}
}

// cacheTestServer is a Server wired like main.go: same capability set, same
// SetCacheable hook, one tool, one prompt and a few resources.
func cacheTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := New(Config{Name: "web-researcher-mcp", Version: "test", SetCacheable: resources.CacheHints})
	mcp.AddTool(srv.MCP(), &mcp.Tool{Name: "noop", Description: "no-op"},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	srv.MCP().AddPrompt(&mcp.Prompt{Name: "p"}, func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{}, nil
	})
	for _, uri := range []string{"lenses://catalog", "stats://tools", "diagnostics://health"} {
		r, h := staticResource(uri)
		srv.MCP().AddResource(r, h)
	}
	return newRealHandlerFor(t, srv, nil)
}

func TestDiscoverAdvertisesOnlyWhatWeServe(t *testing.T) {
	t.Parallel()
	ts := cacheTestServer(t)
	res := mcp2026(t, ts, "server/discover", "", nil)

	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["logging"]; ok {
		t.Errorf("capabilities advertise the deprecated logging feature: %v", caps)
	}
	for _, name := range []string{"tools", "prompts", "resources"} {
		c, ok := caps[name].(map[string]any)
		if !ok {
			t.Errorf("capabilities.%s is missing: %v", name, caps)
			continue
		}
		if c["listChanged"] == true {
			t.Errorf("capabilities.%s.listChanged is true, but we never send list-changed notifications", name)
		}
	}
	if res["ttlMs"] != float64(resources.StaticTTLMs) || res["cacheScope"] != "public" {
		t.Errorf("discover ttlMs/cacheScope = %v/%v, want %d/public", res["ttlMs"], res["cacheScope"], resources.StaticTTLMs)
	}
}

func TestListResultsCarryStaticPublicHints(t *testing.T) {
	t.Parallel()
	ts := cacheTestServer(t)
	for _, method := range []string{"tools/list", "prompts/list", "resources/list", "resources/templates/list"} {
		res := mcp2026(t, ts, method, "", nil)
		if res["ttlMs"] != float64(resources.StaticTTLMs) || res["cacheScope"] != "public" {
			t.Errorf("%s ttlMs/cacheScope = %v/%v, want %d/public", method, res["ttlMs"], res["cacheScope"], resources.StaticTTLMs)
		}
	}
}

func TestResourceReadHintsFollowTheURI(t *testing.T) {
	t.Parallel()
	ts := cacheTestServer(t)
	cases := []struct {
		uri   string
		ttl   float64
		scope string
	}{
		{"lenses://catalog", resources.StaticTTLMs, "public"},
		{"stats://tools", 0, "private"},
		{"diagnostics://health", 0, "private"},
	}
	for _, tc := range cases {
		res := mcp2026(t, ts, "resources/read", tc.uri, map[string]any{"uri": tc.uri})
		if res["ttlMs"] != tc.ttl || res["cacheScope"] != tc.scope {
			t.Errorf("read %s ttlMs/cacheScope = %v/%v, want %v/%s", tc.uri, res["ttlMs"], res["cacheScope"], tc.ttl, tc.scope)
		}
	}
}

func TestMissingResourceIsInvalidParamsWithURI(t *testing.T) {
	t.Parallel()
	ts := cacheTestServer(t)
	const uri = "research://artifact/deadbeef"
	res := mcp2026(t, ts, "resources/read", uri, map[string]any{"uri": uri})
	e, _ := res["error"].(map[string]any)
	if e == nil {
		t.Fatalf("expected an error, got %v", res)
	}
	if e["code"] != float64(-32602) {
		t.Errorf("code = %v, want -32602", e["code"])
	}
	if data, _ := e["data"].(map[string]any); data["uri"] != uri {
		t.Errorf("data = %v, want uri %q", e["data"], uri)
	}
}
