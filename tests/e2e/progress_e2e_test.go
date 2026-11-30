//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Over the stateless 2026-07-28 HTTP transport, a client that sends a
// progressToken gets notifications/progress frames on the response stream of
// its own request, before the final result, with strictly increasing progress.
// Without a token the stream carries only the result.
func TestHTTP_ProgressNotificationsOnTheRequestStream(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<html><head><title>Eiffel</title></head><body><article><p>The Eiffel Tower is a wrought-iron lattice tower in Paris, France. Construction began in 1887 and it was completed in 1889 for the World's Fair, and it remains one of the most visited monuments in the world.</p></article></body></html>`)
	}))
	defer page.Close()
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		type res struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		}
		var rs []res
		for i := 1; i <= 3; i++ {
			rs = append(rs, res{Title: fmt.Sprintf("R%d", i), URL: fmt.Sprintf("%s/p%d", page.URL, i), Content: "snippet"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": rs})
	}))
	defer searx.Close()

	h := newHTTPHarness(t,
		"ALLOW_PRIVATE_IPS=true", "JINA_READER_DISABLED=true",
		"SEARCH_PROVIDER=searxng", "SEARXNG_URL="+searx.URL)

	frames := func(token any) (progress []map[string]any, final map[string]any) {
		meta := meta2026(protocol2026)
		if token != nil {
			meta["progressToken"] = token
		}
		resp := h.post(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: map[string]any{
			"name":      "search_and_scrape",
			"arguments": map[string]any{"query": "Eiffel Tower", "num_results": 3},
			"_meta":     meta,
		}}, map[string]string{"MCP-Protocol-Version": protocol2026, "Mcp-Method": "tools/call", "Mcp-Name": "search_and_scrape"})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data:")
			if !ok {
				continue
			}
			var msg map[string]any
			if json.Unmarshal([]byte(strings.TrimSpace(data)), &msg) != nil {
				continue
			}
			if msg["method"] == "notifications/progress" {
				p, _ := msg["params"].(map[string]any)
				progress = append(progress, p)
			} else if msg["result"] != nil {
				final = msg
			}
		}
		return progress, final
	}

	progress, final := frames("e2e-token")
	if final == nil {
		t.Fatal("no final result on the stream")
	}
	if len(progress) < 2 {
		t.Fatalf("got %d progress notifications, want at least 2", len(progress))
	}
	last := 0.0
	for i, p := range progress {
		if p["progressToken"] != "e2e-token" {
			t.Errorf("notification %d token = %v", i, p["progressToken"])
		}
		v, _ := p["progress"].(float64)
		if v <= last {
			t.Errorf("notification %d: progress %v did not increase past %v", i, v, last)
		}
		last = v
	}

	if progress, final := frames(nil); len(progress) != 0 || final == nil {
		t.Errorf("without a token: %d progress frames and final=%v, want 0 and a result", len(progress), final != nil)
	}
}
