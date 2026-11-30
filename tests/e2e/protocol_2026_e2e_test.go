//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"testing"
)

// These tests drive the real binary with MCP spec 2026-07-28 requests: no
// initialize handshake, protocol version and client capabilities in _meta on
// every request, and the Mcp-Method / Mcp-Name HTTP headers. Legacy
// (initialize-based) behavior is covered by the older e2e tests plus
// TestProtocol2026_LegacyInitializeStillWorks below.

const protocol2026 = "2026-07-28"

// meta2026 builds the per-request _meta block a 2026-07-28 client sends.
func meta2026(version string) map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    version,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "e2e-2026", "version": "1.0.0"},
	}
}

// rpcError is the decoded JSON-RPC error object.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeRPCError(t *testing.T, resp jsonRPCResponse) rpcError {
	t.Helper()
	if len(resp.Error) == 0 {
		t.Fatalf("expected a JSON-RPC error, got result: %s", resp.Result)
	}
	var e rpcError
	if err := json.Unmarshal(resp.Error, &e); err != nil {
		t.Fatalf("decode error object: %v\nraw: %s", err, resp.Error)
	}
	return e
}

// httpReply is the part of an HTTP response the tests assert on, after the body
// has been read and closed.
type httpReply struct {
	Status int
	Header http.Header
}

// post2026Raw sends one 2026-07-28 request and returns the HTTP status, headers
// and raw body without decoding it, so error replies that are not JSON-RPC
// (a 401 or 403 from the transport) can be inspected. params gets the _meta
// block merged in unless it already has one. hdr overrides or adds headers.
func (h *httpHarness) post2026Raw(method, name string, params map[string]any, hdr map[string]string) (httpReply, []byte) {
	h.t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	if _, ok := params["_meta"]; !ok {
		params["_meta"] = meta2026(protocol2026)
	}
	headers := map[string]string{
		"MCP-Protocol-Version": protocol2026,
		"Mcp-Method":           method,
	}
	if name != "" {
		headers["Mcp-Name"] = name
	}
	for k, v := range hdr {
		headers[k] = v
	}
	resp := h.post(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: method, Params: params}, headers)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	return httpReply{Status: resp.StatusCode, Header: resp.Header}, raw
}

// post2026 is post2026Raw plus decoding of the JSON-RPC reply (SSE or JSON).
func (h *httpHarness) post2026(method, name string, params map[string]any, hdr map[string]string) (httpReply, jsonRPCResponse) {
	h.t.Helper()
	reply, raw := h.post2026Raw(method, name, params, hdr)
	resp := &http.Response{
		StatusCode: reply.Status,
		Header:     reply.Header,
		Body:       io.NopCloser(bytes.NewReader(raw)),
	}
	return reply, parseRPCBody(h.t, resp)
}

// resultMap decodes a successful result into a generic map.
func resultMap(t *testing.T, resp jsonRPCResponse) map[string]any {
	t.Helper()
	if len(resp.Error) != 0 {
		t.Fatalf("unexpected JSON-RPC error: %s", resp.Error)
	}
	var m map[string]any
	if err := json.Unmarshal(resp.Result, &m); err != nil {
		t.Fatalf("decode result: %v\nraw: %s", err, resp.Result)
	}
	return m
}

func TestProtocol2026_Discover(t *testing.T) {
	h := newHTTPHarness(t)
	httpResp, resp := h.post2026("server/discover", "", nil, nil)
	if httpResp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200", httpResp.Status)
	}
	res := resultMap(t, resp)

	if res["resultType"] != "complete" {
		t.Errorf("resultType = %v, want complete", res["resultType"])
	}
	versions, _ := res["supportedVersions"].([]any)
	got := make([]string, 0, len(versions))
	for _, v := range versions {
		got = append(got, v.(string))
	}
	for _, want := range []string{protocol2026, "2025-11-25", "2025-06-18", "2025-03-26"} {
		if !slices.Contains(got, want) {
			t.Errorf("supportedVersions %v is missing %s", got, want)
		}
	}
	if _, ok := res["ttlMs"].(float64); !ok {
		t.Errorf("ttlMs missing or not a number: %v", res["ttlMs"])
	}
	if scope := res["cacheScope"]; scope != "public" && scope != "private" {
		t.Errorf("cacheScope = %v, want public or private", scope)
	}
	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("capabilities has no tools: %v", caps)
	}
	m, _ := res["_meta"].(map[string]any)
	if info, _ := m["io.modelcontextprotocol/serverInfo"].(map[string]any); info["name"] != "web-researcher-mcp" {
		t.Errorf("_meta serverInfo = %v, want name web-researcher-mcp", m["io.modelcontextprotocol/serverInfo"])
	}
}

func TestProtocol2026_ToolsListIsSortedAndCacheable(t *testing.T) {
	h := newHTTPHarness(t)
	httpResp, resp := h.post2026("tools/list", "", nil, nil)
	if httpResp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200", httpResp.Status)
	}
	res := resultMap(t, resp)
	if res["resultType"] != "complete" {
		t.Errorf("resultType = %v, want complete", res["resultType"])
	}
	if _, ok := res["ttlMs"].(float64); !ok {
		t.Errorf("ttlMs missing or not a number: %v", res["ttlMs"])
	}
	if scope := res["cacheScope"]; scope != "public" && scope != "private" {
		t.Errorf("cacheScope = %v, want public or private", scope)
	}
	tools, _ := res["tools"].([]any)
	if len(tools) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if !sort.StringsAreSorted(names) {
		t.Errorf("tools are not in deterministic (sorted) order: %v", names)
	}
}

func TestProtocol2026_ToolCallValidationErrorIsToolError(t *testing.T) {
	h := newHTTPHarness(t)
	// web_search requires "query"; schema validation fails before any network call.
	httpResp, resp := h.post2026("tools/call", "web_search", map[string]any{
		"name": "web_search", "arguments": map[string]any{},
	}, nil)
	if httpResp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (tool errors are results, not HTTP errors)", httpResp.Status)
	}
	res := resultMap(t, resp)
	if res["isError"] != true {
		t.Errorf("isError = %v, want true", res["isError"])
	}
	if res["resultType"] != "complete" {
		t.Errorf("resultType = %v, want complete", res["resultType"])
	}
}

func TestProtocol2026_MissingMeta(t *testing.T) {
	h := newHTTPHarness(t)
	httpResp := h.post(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list", Params: map[string]any{}},
		map[string]string{"MCP-Protocol-Version": protocol2026, "Mcp-Method": "tools/list"})
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", httpResp.StatusCode)
	}
	e := decodeRPCError(t, parseRPCBody(t, httpResp))
	if e.Code != -32602 {
		t.Errorf("code = %d, want -32602", e.Code)
	}
}

func TestProtocol2026_UnsupportedVersion(t *testing.T) {
	h := newHTTPHarness(t)
	httpResp, resp := h.post2026("tools/list", "", map[string]any{"_meta": meta2026("2099-01-01")},
		map[string]string{"MCP-Protocol-Version": "2099-01-01"})
	if httpResp.Status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", httpResp.Status)
	}
	e := decodeRPCError(t, resp)
	if e.Code != -32022 {
		t.Fatalf("code = %d, want -32022 (UnsupportedProtocolVersion)", e.Code)
	}
	var data struct {
		Supported []string `json:"supported"`
		Requested string   `json:"requested"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("decode error data: %v\nraw: %s", err, e.Data)
	}
	if !slices.Contains(data.Supported, protocol2026) || data.Requested != "2099-01-01" {
		t.Errorf("data = %+v, want supported to include %s and requested 2099-01-01", data, protocol2026)
	}
}

func TestProtocol2026_HeaderMismatch(t *testing.T) {
	h := newHTTPHarness(t)
	// Mcp-Method says tools/call, the body says tools/list.
	httpResp, resp := h.post2026("tools/list", "", nil, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "web_search"})
	if httpResp.Status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", httpResp.Status)
	}
	if e := decodeRPCError(t, resp); e.Code != -32020 {
		t.Errorf("code = %d, want -32020 (HeaderMismatch)", e.Code)
	}
}

func TestProtocol2026_UnknownTool(t *testing.T) {
	h := newHTTPHarness(t)
	_, resp := h.post2026("tools/call", "no_such_tool", map[string]any{
		"name": "no_such_tool", "arguments": map[string]any{},
	}, nil)
	if e := decodeRPCError(t, resp); e.Code != -32602 {
		t.Errorf("code = %d, want -32602", e.Code)
	}
}

func TestProtocol2026_ResourceNotFound(t *testing.T) {
	h := newHTTPHarness(t)
	const uri = "stats://does-not-exist"
	_, resp := h.post2026("resources/read", uri, map[string]any{"uri": uri}, nil)
	e := decodeRPCError(t, resp)
	if e.Code != -32602 {
		t.Fatalf("code = %d, want -32602 (never the retired -32002)", e.Code)
	}
	var data struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil || data.URI != uri {
		t.Errorf("error data = %s, want {\"uri\":%q}", e.Data, uri)
	}
}

func TestProtocol2026_UnknownAndRemovedMethods(t *testing.T) {
	h := newHTTPHarness(t)
	// ping and logging/setLevel were removed in 2026-07-28.
	for _, method := range []string{"foo/bar", "ping", "logging/setLevel"} {
		httpResp, resp := h.post2026(method, "", nil, nil)
		if httpResp.Status != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", method, httpResp.Status)
		}
		if e := decodeRPCError(t, resp); e.Code != -32601 {
			t.Errorf("%s: code = %d, want -32601", method, e.Code)
		}
	}
}

func TestProtocol2026_SessionIDIsIgnored(t *testing.T) {
	h := newHTTPHarness(t)
	httpResp, resp := h.post2026("tools/list", "", nil, map[string]string{"Mcp-Session-Id": "client-made-up"})
	if httpResp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (stray session id must be ignored)", httpResp.Status)
	}
	if got := httpResp.Header.Get("Mcp-Session-Id"); got != "" {
		t.Errorf("response carries Mcp-Session-Id %q; sessions were removed in 2026-07-28", got)
	}
	_ = resultMap(t, resp)
}

func TestProtocol2026_GetAndDeleteAreNotAllowed(t *testing.T) {
	h := newHTTPHarness(t)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, err := http.NewRequestWithContext(t.Context(), method, h.baseURL+"/mcp/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatalf("%s /mcp/: %v", method, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d, want 405", method, resp.StatusCode)
		}
	}
}

func TestProtocol2026_NotificationIsAccepted(t *testing.T) {
	h := newHTTPHarness(t)
	resp := h.post(jsonRPCRequest{
		JSONRPC: "2.0", Method: "notifications/cancelled",
		Params: map[string]any{"requestId": 99, "_meta": meta2026(protocol2026)},
	}, map[string]string{"MCP-Protocol-Version": protocol2026, "Mcp-Method": "notifications/cancelled"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status = %d, want 202", resp.StatusCode)
	}
}

// Backward compatibility: a 2025-11-25 client still performs initialize and
// gets a working server. The server must negotiate down, not reject.
func TestProtocol2026_LegacyInitializeStillWorks(t *testing.T) {
	h := newHTTPHarness(t)
	resp := h.rpc(jsonRPCRequest{
		JSONRPC: "2.0", ID: 1, Method: "initialize",
		Params: map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "legacy", "version": "1"},
		},
	})
	res := resultMap(t, resp)
	if res["protocolVersion"] != "2025-11-25" {
		t.Errorf("protocolVersion = %v, want 2025-11-25", res["protocolVersion"])
	}
}

// STDIO speaks the same stateless protocol: discover and tools/list work with
// no initialize first.
func TestProtocol2026_STDIO_NoInitialize(t *testing.T) {
	h := newMCPTestHarness(t)
	defer h.shutdown()

	h.send(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "server/discover",
		Params: map[string]any{"_meta": meta2026(protocol2026)}})
	disc := resultMap(t, h.readResponse())
	if disc["resultType"] != "complete" {
		t.Errorf("discover resultType = %v, want complete", disc["resultType"])
	}
	versions, _ := disc["supportedVersions"].([]any)
	if !slices.Contains(versions, any(protocol2026)) {
		t.Errorf("supportedVersions %v is missing %s", versions, protocol2026)
	}

	h.send(jsonRPCRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list",
		Params: map[string]any{"_meta": meta2026(protocol2026)}})
	list := resultMap(t, h.readResponse())
	if tools, _ := list["tools"].([]any); len(tools) == 0 {
		t.Error("tools/list over STDIO returned no tools")
	}
}
