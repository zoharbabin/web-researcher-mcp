//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// httpHarness runs the compiled binary as a real HTTP MCP server (PORT set) and
// drives it over the Streamable HTTP transport exactly as a network client
// would: raw POSTs to /mcp/, Mcp-Session-Id propagation, and SSE response
// framing. It reuses buildBinary/projectRoot from e2e_test.go.
//
// These tests are network-free by construction: CHROME_PATH=disabled keeps the
// browser tier off the test host, and the only tool exercised (web_search) is
// pointed at a loopback address, which the server refuses to call. It is
// asserted for transport success, not provider results, so no API keys or
// outbound calls are needed.
// stderrTailBytes bounds the server log a harness keeps for failure messages.
// The server logs several hundred bytes per request, so an unbounded buffer
// exhausts the runner's memory during the soak test.
const stderrTailBytes = 1 << 20

// tailBuffer is a concurrency-safe io.Writer that keeps the last
// stderrTailBytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	// Trim at twice the bound so a write rarely has to copy.
	if len(b.buf) > 2*stderrTailBytes {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-stderrTailBytes:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf[max(0, len(b.buf)-stderrTailBytes):])
}

// newHarnessClient keeps enough idle connections for the soak test's workers.
// The default of 2 per host makes concurrent callers open a new socket per
// request until the host runs out of ephemeral ports.
func newHarnessClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 64
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
}

type httpHarness struct {
	t         *testing.T
	cmd       *exec.Cmd
	baseURL   string
	sessionID string
	stderr    *tailBuffer
	client    *http.Client
	extraHdr  map[string]string // headers injected on every /mcp/ request
}

// freePort asks the kernel for an unused TCP port, then releases it. A small
// TOCTOU window exists between Close and the child binding it; the readiness
// poll in newHTTPHarness closes that gap by retrying until the server answers.
func freePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve free port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

// newHTTPHarness builds the binary, starts it in HTTP mode on a free port, and
// blocks until /health/ready answers. extraEnv is appended after the baseline
// env (CHROME_PATH=disabled) so callers can enable OAuth, scopes, CORS, etc.
func newHTTPHarness(t *testing.T, extraEnv ...string) *httpHarness {
	t.Helper()
	binPath := buildBinary(t)
	port := freePort(t)

	env := append([]string{
		"CHROME_PATH=disabled", // host has no Chromium; keep tests network-free
		// Without this, web_search reaches a real search engine and can
		// outlast the client timeout.
		"SEARCH_PROVIDER=searxng",
		"SEARXNG_URL=http://127.0.0.1:1",
		"SEARCH_ROUTING=",
		fmt.Sprintf("PORT=%d", port),
	}, extraEnv...)

	cmd := exec.CommandContext(t.Context(), binPath)
	cmd.Env = append(os.Environ(), env...)

	stderr := &tailBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start HTTP server: %v", err)
	}

	h := &httpHarness{
		t:        t,
		cmd:      cmd,
		baseURL:  fmt.Sprintf("http://127.0.0.1:%d", port),
		stderr:   stderr,
		client:   newHarnessClient(),
		extraHdr: map[string]string{},
	}
	t.Cleanup(h.shutdown)

	h.waitReady()
	return h
}

// waitReady polls /health/ready until it returns 200 "ready" or the deadline
// elapses. On timeout it dumps captured stderr so a startup failure (bad
// config, port clash, the lifecycle regression this whole suite guards) is
// immediately diagnosable rather than a bare "connection refused".
func (h *httpHarness) waitReady() {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		// Detect early process exit (the historical Docker bug: HTTP torn down
		// by stdin EOF) instead of polling a dead server for the full timeout.
		if h.cmd.ProcessState != nil {
			h.t.Fatalf("server exited before readiness:\n%s", h.stderr.String())
		}
		req, reqErr := http.NewRequestWithContext(h.t.Context(), http.MethodGet, h.baseURL+"/health/ready", nil)
		if reqErr != nil {
			h.t.Fatalf("build readiness request: %v", reqErr)
		}
		resp, err := h.client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.TrimSpace(string(body)) == "ready" {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatalf("server not ready within 15s:\n%s", h.stderr.String())
}

// post sends a JSON-RPC message to /mcp/ (/mcp answers directly too, see
// TestHTTP_MCPPathWithoutSlash; this helper keeps the legacy form). It sets the
// dual Accept the Streamable HTTP handler requires, propagates the negotiated
// Mcp-Session-Id, and applies any per-harness extra headers (auth, request-id).
// It returns the raw *http.Response so callers can assert status/headers before
// the body is consumed.
func (h *httpHarness) post(body any, hdr map[string]string) *http.Response {
	h.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		h.t.Fatalf("marshal request: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		h.baseURL+"/mcp/", bytes.NewReader(data))
	if err != nil {
		h.t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if h.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", h.sessionID)
	}
	for k, v := range h.extraHdr {
		req.Header.Set(k, v)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("POST /mcp/: %v", err)
	}
	return resp
}

// rpc sends a JSON-RPC request, asserts a 200, parses the (SSE-framed) body,
// and returns the decoded response. It captures the Mcp-Session-Id from the
// first (initialize) response so subsequent calls join the same session.
func (h *httpHarness) rpc(msg jsonRPCRequest) jsonRPCResponse {
	h.t.Helper()
	resp := h.post(msg, nil)
	defer resp.Body.Close()

	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" && h.sessionID == "" {
		h.sessionID = sid
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		h.t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
	}
	return parseRPCBody(h.t, resp)
}

// parseRPCBody decodes a Streamable HTTP response body. With the default
// handler options the body is text/event-stream: zero or more `data: <json>`
// lines. It returns the first JSON-RPC object found, tolerating SSE comment /
// event: / ping lines and (defensively) a plain application/json body.
func parseRPCBody(t *testing.T, resp *http.Response) jsonRPCResponse {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	ct := resp.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/json") {
		var out jsonRPCResponse
		if err := json.Unmarshal(bytes.TrimSpace(raw), &out); err != nil {
			t.Fatalf("parse JSON body: %v\nraw: %s", err, raw)
		}
		return out
	}

	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		payload, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue // comment, event:, id:, or blank framing line
		}
		payload = strings.TrimSpace(payload)
		if payload == "" {
			continue
		}
		var out jsonRPCResponse
		if err := json.Unmarshal([]byte(payload), &out); err != nil {
			continue // not the JSON-RPC data frame (e.g. a keep-alive ping)
		}
		return out
	}
	t.Fatalf("no JSON-RPC data frame in SSE response (content-type %q):\n%s", ct, raw)
	return jsonRPCResponse{}
}

// initialize performs the MCP handshake over HTTP and captures the session ID.
func (h *httpHarness) initialize() {
	h.t.Helper()
	resp := h.rpc(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
		Params: map[string]interface{}{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]interface{}{},
			"clientInfo":      map[string]interface{}{"name": "http-e2e", "version": "1.0.0"},
		},
	})
	if resp.Error != nil {
		h.t.Fatalf("initialize error: %s", resp.Error)
	}
	// go-sdk >=1.7.0 stateless mode ignores Mcp-Session-Id entirely (see
	// modelcontextprotocol/go-sdk#952), so the server no longer returns one.
	// The notification has no response; fire-and-forget.
	notif := h.post(jsonRPCRequest{JSONRPC: "2.0", Method: "notifications/initialized"}, nil)
	_ = notif.Body.Close()
}

// callTool invokes a tool over HTTP and returns the raw result payload.
func (h *httpHarness) callTool(id int, name string, args map[string]interface{}) jsonRPCResponse {
	h.t.Helper()
	return h.rpc(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "tools/call",
		Params:  map[string]interface{}{"name": name, "arguments": args},
	})
}

func (h *httpHarness) shutdown() {
	if h.cmd.Process == nil {
		return
	}
	_ = h.cmd.Process.Signal(os.Interrupt)

	done := make(chan error, 1)
	go func() { done <- h.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = h.cmd.Process.Kill()
	}
}

// TestHTTP_Lifecycle is the core guard for the main.go fix: with PORT set the
// process must stay alive serving HTTP (not exit on stdin EOF) and complete a
// full MCP handshake + tool call over the network transport.
func TestHTTP_Lifecycle(t *testing.T) {
	h := newHTTPHarness(t)
	h.initialize()

	t.Run("ListTools", func(t *testing.T) {
		resp := h.rpc(jsonRPCRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list"})
		if resp.Error != nil {
			t.Fatalf("tools/list error: %s", resp.Error)
		}
		var result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("parse tools: %v", err)
		}
		if len(result.Tools) == 0 {
			t.Fatal("expected at least one tool over HTTP")
		}
	})

	t.Run("CallTool", func(t *testing.T) {
		resp := h.callTool(3, "web_search", map[string]interface{}{"query": "test query"})
		if resp.ID != float64(3) {
			t.Fatalf("expected ID 3, got %v", resp.ID)
		}
	})
}

// TestHTTP_ToolParity asserts the same tool call succeeds over HTTP just as it
// does over STDIO (TestMCPLifecycle/CallTool), proving transport parity: the
// MCP layer behaves identically regardless of transport.
func TestHTTP_ToolParity(t *testing.T) {
	h := newHTTPHarness(t)
	h.initialize()

	resp := h.callTool(7, "web_search", map[string]interface{}{"query": "parity check"})
	if resp.Error != nil {
		t.Fatalf("web_search over HTTP returned protocol error: %s", resp.Error)
	}
	if resp.Result == nil {
		t.Fatal("expected a tools/call result over HTTP")
	}
}

// TestHTTP_OversizedBody_413 proves the MaxBytesReader cap (C2) rejects an
// oversized POST before it can exhaust memory. The body must exceed
// MAX_REQUEST_BODY; the SDK surfaces the truncated read as an error status.
func TestHTTP_OversizedBody_413(t *testing.T) {
	h := newHTTPHarness(t, "MAX_REQUEST_BODY_BYTES=1024")
	h.initialize()

	// A ~64KB query dwarfs the 1KB cap. Send raw so we can read the status code
	// directly rather than through rpc()'s 200 assertion.
	big := strings.Repeat("a", 64*1024)
	resp := h.post(jsonRPCRequest{
		JSONRPC: "2.0", ID: 9, Method: "tools/call",
		Params: map[string]interface{}{"name": "web_search", "arguments": map[string]interface{}{"query": big}},
	}, nil)
	defer resp.Body.Close()

	// The SDK maps an over-cap body read to 4xx; we accept any client-error
	// status (413 Payload Too Large or 400 Bad Request) — the contract is
	// "rejected, not OK", not a specific code.
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("oversized body should be rejected with 4xx, got %d: %s", resp.StatusCode, body)
	}
}

// TestHTTP_SecurityHeaders asserts the static security headers are present on
// every response (set unconditionally by the securityHeaders middleware).
func TestHTTP_SecurityHeaders(t *testing.T) {
	h := newHTTPHarness(t)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.baseURL+"/health/ready", nil)
	if err != nil {
		t.Fatalf("build /health/ready request: %v", err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("GET /health/ready: %v", err)
	}
	defer resp.Body.Close()

	want := map[string]string{
		"X-Content-Type-Options":    "nosniff",
		"X-Frame-Options":           "DENY",
		"Cache-Control":             "no-store",
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
	}
	for k, v := range want {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("header %s = %q, want %q", k, got, v)
		}
	}
}

// TestHTTP_RequestIDEcho asserts the requestIDMiddleware echoes a client-
// supplied X-Request-Id (sanitized) back on the response for audit correlation.
func TestHTTP_RequestIDEcho(t *testing.T) {
	h := newHTTPHarness(t)

	const want = "e2e-correlation-12345"
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet,
		h.baseURL+"/health/ready", nil)
	req.Header.Set("X-Request-Id", want)
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	if got := resp.Header.Get("X-Request-Id"); got != want {
		t.Errorf("X-Request-Id echoed as %q, want %q", got, want)
	}
}

// TestHTTP_CORSReflection asserts an allowed Origin is reflected and a
// disallowed one is not, when ALLOWED_ORIGINS is configured (fail-closed list).
func TestHTTP_CORSReflection(t *testing.T) {
	const allowed = "https://app.example.com"
	h := newHTTPHarness(t, "ALLOWED_ORIGINS="+allowed)

	t.Run("Allowed", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, h.baseURL+"/health/ready", nil)
		req.Header.Set("Origin", allowed)
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		defer resp.Body.Close()
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != allowed {
			t.Errorf("allowed origin reflected as %q, want %q", got, allowed)
		}
	})

	t.Run("Denied", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, h.baseURL+"/health/ready", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		defer resp.Body.Close()
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("disallowed origin should not be reflected, got %q", got)
		}
	})
}

// TestHTTP_CORSDefaultDeny asserts the secure-by-default posture (#84): with no
// ALLOWED_ORIGINS and no CORS_STRICT override, a cross-origin request is denied
// (no Access-Control-Allow-Origin reflected). This is the fail-closed default.
func TestHTTP_CORSDefaultDeny(t *testing.T) {
	h := newHTTPHarness(t) // no ALLOWED_ORIGINS, no CORS_STRICT → default fail-closed

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, h.baseURL+"/health/ready", nil)
	req.Header.Set("Origin", "https://anything.example.com")
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("default config should deny cross-origin, but reflected %q", got)
	}
}

// TestHTTP_CORSEscapeHatch asserts the documented opt-out: CORS_STRICT=false
// with an empty ALLOWED_ORIGINS restores the legacy permissive reflect-any
// behavior, so operators relying on the old default have a one-env-var path.
func TestHTTP_CORSEscapeHatch(t *testing.T) {
	h := newHTTPHarness(t, "CORS_STRICT=false")

	const origin = "https://legacy.example.com"
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, h.baseURL+"/health/ready", nil)
	req.Header.Set("Origin", origin)
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
		t.Errorf("CORS_STRICT=false should reflect any origin, got %q want %q", got, origin)
	}
}

// TestHTTP_MCPPathWithoutSlash guards the single-endpoint rule: POST /mcp must
// answer directly. A redirect to /mcp/ breaks clients that do not follow it.
func TestHTTP_MCPPathWithoutSlash(t *testing.T) {
	h := newHTTPHarness(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.baseURL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "server/discover")
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp: status %d (Location %q), want 200 with no redirect", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// TestHTTP_MCPOriginValidation: with the default CORS_STRICT=true, a request
// carrying an unlisted Origin is refused with 403 on the MCP endpoint, a listed
// Origin passes, and a request without Origin (non-browser client) passes.
func TestHTTP_MCPOriginValidation(t *testing.T) {
	h := newHTTPHarness(t, "ALLOWED_ORIGINS=https://app.example")
	body := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	do := func(origin string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.baseURL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "server/discover")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for origin, want := range map[string]int{
		"":                     http.StatusOK,
		"https://app.example":  http.StatusOK,
		"https://evil.example": http.StatusForbidden,
		"null":                 http.StatusForbidden,
	} {
		if got := do(origin); got != want {
			t.Errorf("Origin %q: status %d, want %d", origin, got, want)
		}
	}
}

// With BIND_ADDR=127.0.0.1 the server still answers on loopback, and its SSE
// replies carry X-Accel-Buffering: no so reverse proxies do not hold them back.
func TestHTTP_BindAddrAndNoProxyBuffering(t *testing.T) {
	h := newHTTPHarness(t, "BIND_ADDR=127.0.0.1")
	resp := h.post(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "initialize", Params: map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "bind-e2e", "version": "1"},
	}}, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}
}
