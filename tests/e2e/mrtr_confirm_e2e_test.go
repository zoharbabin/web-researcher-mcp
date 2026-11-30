//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// research_panel can ask the user to confirm a costly call as a multi
// round-trip request (SEP-2322): round one returns input_required, the client
// answers and retries the same call. This drives the real binary over stateless
// 2026-07-28 HTTP, with a fake Ollama as the only panel model.
func TestHTTP_PanelCostConfirmationRoundTrip(t *testing.T) {
	var modelCalls atomic.Int32
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"model":"llama3.2","created_at":"2026-01-01T00:00:00Z","message":{"role":"assistant","content":"The sky is blue."},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":4}`)
	}))
	defer ollama.Close()

	prices := filepath.Join(t.TempDir(), "prices.json")
	if err := os.WriteFile(prices, []byte(`{"ollama/llama3.2":{"input_per_1k":1,"output_per_1k":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHTTPHarness(t,
		"ALLOW_PRIVATE_IPS=true",
		"OLLAMA_BASE_URL="+ollama.URL,
		"RESEARCH_PANEL_PRICE_TABLE_PATH="+prices,
		"RESEARCH_PANEL_CONFIRM_ABOVE_COST_USD=0.5",
		"MRTR_STATE_KEY=e2e-state-key-e2e-state-key-0123",
	)

	call := func(withElicitation bool, extra map[string]any) map[string]any {
		meta := meta2026(protocol2026)
		if withElicitation {
			meta["io.modelcontextprotocol/clientCapabilities"] = map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
		}
		params := map[string]any{
			"name":      "research_panel",
			"arguments": map[string]any{"query": "What is the sky's color?", "use_cache": false},
			"_meta":     meta,
		}
		for k, v := range extra {
			params[k] = v
		}
		reply, rpc := h.post2026("tools/call", "research_panel", params, nil)
		if reply.Status != http.StatusOK {
			t.Fatalf("status %d: %s", reply.Status, rpc.Error)
		}
		var res map[string]any
		if err := json.Unmarshal(rpc.Result, &res); err != nil {
			t.Fatalf("result: %v\n%s", err, rpc.Result)
		}
		return res
	}
	answer := func(action string, proceed bool) map[string]any {
		return map[string]any{"confirm_cost": map[string]any{"action": action, "content": map[string]any{"proceed": proceed}}}
	}

	// Round one: asked, and no model has been called.
	first := call(true, nil)
	if first["resultType"] != "input_required" {
		t.Fatalf("round one resultType = %v, want input_required: %v", first["resultType"], first)
	}
	state, _ := first["requestState"].(string)
	reqs, _ := first["inputRequests"].(map[string]any)
	ask, _ := reqs["confirm_cost"].(map[string]any)
	if state == "" || ask["method"] != "elicitation/create" {
		t.Fatalf("round one should carry a requestState and an elicitation request: %v", first)
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("a model was called (%d) before the user confirmed", modelCalls.Load())
	}

	// Declined: tool error, still no model call.
	declined := call(true, map[string]any{"requestState": state, "inputResponses": answer("accept", false)})
	if declined["isError"] != true || modelCalls.Load() != 0 {
		t.Errorf("declined: isError=%v modelCalls=%d, want an error and 0 calls", declined["isError"], modelCalls.Load())
	}

	// A tampered state is refused.
	tampered := call(true, map[string]any{"requestState": state + "x", "inputResponses": answer("accept", true)})
	if tampered["isError"] != true || modelCalls.Load() != 0 {
		t.Errorf("tampered state: isError=%v modelCalls=%d, want an error and 0 calls", tampered["isError"], modelCalls.Load())
	}

	// Accepted: the panel runs.
	done := call(true, map[string]any{"requestState": state, "inputResponses": answer("accept", true)})
	if done["resultType"] != "complete" || done["isError"] == true {
		t.Fatalf("accepted call should complete: %v", done)
	}
	if modelCalls.Load() != 1 {
		t.Errorf("model called %d times after confirmation, want 1", modelCalls.Load())
	}

	// A client that cannot answer is never asked: the call just runs.
	before := modelCalls.Load()
	plain := call(false, nil)
	if plain["resultType"] != "complete" || modelCalls.Load() != before+1 {
		t.Errorf("client without elicitation: resultType=%v calls=%d, want complete and one more call", plain["resultType"], modelCalls.Load())
	}
}
