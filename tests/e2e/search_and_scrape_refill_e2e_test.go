//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/razvandimescu/gopdf/pdf"
)

// TestSearchAndScrapeRefill_E2E drives search_and_scrape through the real
// binary, the real SearXNG provider and the real scrape pipeline (#900). A
// local SearXNG-shaped server returns 10 results that point at a local origin
// with one behavior per path. The SearXNG provider cuts results to the
// NumResults it is given, so urlsSearched also proves the tool asked for
// num_results + 3.
func TestSearchAndScrapeRefill_E2E(t *testing.T) {
	var mu sync.Mutex
	var origin string          // base URL of the current subtest's origin
	var current map[int]string // the current subtest's routes
	searx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		base, routes := origin, current
		mu.Unlock()
		type res struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		}
		var results []res
		for i := 1; i <= 10; i++ {
			results = append(results, res{Title: fmt.Sprintf("Result %d", i), URL: base + refillE2EPath(i, routes), Content: "snippet"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer searx.Close()

	h := newMCPTestHarness(t,
		"ALLOW_PRIVATE_IPS=true",
		"JINA_READER_DISABLED=true",
		"CHROME_PATH=disabled",
		"SEARCH_PROVIDER=searxng",
		"SEARXNG_URL="+searx.URL,
	)
	defer h.shutdown()

	h.send(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
		Params: map[string]interface{}{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]interface{}{},
			"clientInfo":      map[string]interface{}{"name": "e2e-refill-test", "version": "1.0.0"},
		},
	})
	if resp := h.readResponse(); resp.Error != nil {
		t.Fatalf("initialize returned error: %s", resp.Error)
	}
	h.send(jsonRPCRequest{JSONRPC: "2.0", Method: "notifications/initialized"})

	scanPDF := buildScannedPDF(t)
	nextID := 2
	call := func(t *testing.T, routes map[int]string, query string, n int) (map[string]any, func(int) int32, string) {
		t.Helper()
		base, hits := refillE2EOrigin(t, routes, scanPDF)
		mu.Lock()
		origin, current = base, routes
		mu.Unlock()
		h.send(jsonRPCRequest{
			JSONRPC: "2.0",
			ID:      nextID,
			Method:  "tools/call",
			Params: map[string]interface{}{
				"name":      "search_and_scrape",
				"arguments": map[string]interface{}{"query": query, "num_results": n},
			},
		})
		nextID++
		resp := h.readResponse()
		if resp.Error != nil {
			t.Fatalf("search_and_scrape transport error: %s", resp.Error)
		}
		var res struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(resp.Result, &res); err != nil || len(res.Content) == 0 {
			t.Fatalf("bad tool result: %v raw=%s", err, resp.Result)
		}
		if res.IsError {
			t.Fatalf("search_and_scrape returned isError: %s", res.Content[0].Text)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
			t.Fatalf("tool output not JSON: %v raw=%s", err, res.Content[0].Text)
		}
		return out, hits, base
	}

	// capHeld checks the attempt cap: nothing past num_results + 3 is fetched.
	capHeld := func(t *testing.T, hits func(int) int32, from int) {
		t.Helper()
		for i := from; i <= 10; i++ {
			if n := hits(i); n != 0 {
				t.Errorf("/%d fetched %d times, want 0 (past the num_results + 3 cap)", i, n)
			}
		}
	}

	t.Run("blocked_page_replaced", func(t *testing.T) {
		out, hits, base := call(t, map[int]string{1: "ok", 2: "403"}, "Eiffel Tower blocked", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/1", "/3", "/4")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/2")
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsReplaced": 1, "urlsScraped": 3, "urlsFailed": 1, "urlsSearched": 6})
		// The refill wave tries the whole pool (/4-/6) and keeps only /4.
		for i := 4; i <= 6; i++ {
			if hits(i) == 0 {
				t.Errorf("/%d was not tried by the refill wave", i)
			}
		}
		capHeld(t, hits, 7)
	})

	t.Run("refill_page_fails_too", func(t *testing.T) {
		// /2 is blocked and so is its first refill /4 (a site that blocks scrapers
		// often ranks twice). /5 covers the gap and /6 is dropped.
		out, hits, base := call(t, map[int]string{2: "403", 4: "403"}, "Eiffel Tower refill fails too", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/1", "/3", "/5")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/2", "/4")
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsReplaced": 1, "urlsScraped": 3, "urlsFailed": 2})
		capHeld(t, hits, 7)
	})

	t.Run("empty_pages_replaced", func(t *testing.T) {
		// /2 is an empty HTML body (fails inside the pipeline). /3.pdf is a PDF
		// with no text layer (the pipeline returns an empty success).
		out, _, base := call(t, map[int]string{1: "ok", 2: "empty", 3: "scan"}, "Eiffel Tower empty", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/1", "/4", "/5")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/2", "/3.pdf")
		failures, _ := out["scrapeFailures"].([]any)
		for _, f := range failures {
			if m, _ := f.(map[string]any); m["kind"] != "content_empty" {
				t.Errorf("%v kind = %v, want content_empty", m["url"], m["kind"])
			}
		}
		if len(failures) == 2 {
			want := "PDF has 2 pages but no text layer (scanned images). OCR is not supported."
			if got := failures[1].(map[string]any)["reason"]; got != want {
				t.Errorf("scanned PDF reason = %v, want %q", got, want)
			}
		}
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsReplaced": 2})
	})

	t.Run("refill_runs_out_partial", func(t *testing.T) {
		// Only /1 is readable. Wave 1 tries /1../3 (2 fail). The refill wave
		// tries the whole pool (/4-/6), which also fails. The tool delivers 1
		// source, reports partial, lists all 5 failures, and never goes past /6.
		routes := map[int]string{}
		for i := 2; i <= 10; i++ {
			routes[i] = "403"
		}
		out, hits, base := call(t, routes, "Eiffel Tower partial", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/1")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/2", "/3", "/4", "/5", "/6")
		if out["status"] != "partial" {
			t.Errorf("status = %v, want partial", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsScraped": 1, "urlsFailed": 5, "urlsReplaced": 0, "urlsSearched": 6})
		capHeld(t, hits, 7)
	})

	t.Run("empty_refill_covered_by_next", func(t *testing.T) {
		// /2 is blocked. Its first refill /4.pdf scrapes as an empty success, so
		// it is listed and not counted as replaced. /5 covers the gap.
		out, hits, base := call(t, map[int]string{2: "403", 4: "scan"}, "Eiffel Tower empty refill", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/1", "/3", "/5")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/2", "/4.pdf")
		if failures, _ := out["scrapeFailures"].([]any); len(failures) == 2 {
			if m, _ := failures[1].(map[string]any); m["kind"] != "content_empty" {
				t.Errorf("/4.pdf kind = %v, want content_empty", m["kind"])
			}
		}
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsReplaced": 1, "urlsScraped": 3, "urlsFailed": 2})
		capHeld(t, hits, 7)
	})

	t.Run("rank_order_with_mixed_failures", func(t *testing.T) {
		// #1 blocked and #3 empty in wave 1. The refill wave keeps /4 and /5,
		// appended after /2, so delivered sources stay in rank order. /6 is
		// tried with the pool and dropped.
		out, hits, base := call(t, map[int]string{1: "403", 3: "empty"}, "Eiffel Tower mixed", 3)
		refillE2EPaths(t, "sources", out["sources"], base, "/2", "/4", "/5")
		refillE2EPaths(t, "scrapeFailures", out["scrapeFailures"], base, "/1", "/3")
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsReplaced": 2, "urlsScraped": 3, "urlsFailed": 2})
		capHeld(t, hits, 7)
	})

	t.Run("all_fail", func(t *testing.T) {
		routes := map[int]string{}
		for i := 1; i <= 10; i++ {
			routes[i] = "403"
		}
		out, hits, _ := call(t, routes, "Eiffel Tower all fail", 3)
		// Attempt cap: num_results + 3 = 6 distinct URLs are tried, never a
		// 7th. Each URL is fetched once per scrape tier, so every tried URL
		// shows the same hit count.
		perURL := hits(1)
		if perURL == 0 {
			t.Fatalf("/1 was never fetched")
		}
		for i := 1; i <= 10; i++ {
			want := int32(0)
			if i <= 6 {
				want = perURL
			}
			if n := hits(i); n != want {
				t.Errorf("/%d fetched %d times, want %d", i, n, want)
			}
		}
		if out["status"] != "failed" {
			t.Errorf("status = %v, want failed", out["status"])
		}
		refillE2ESummary(t, out, map[string]float64{"urlsFailed": 6, "urlsReplaced": 0, "urlsScraped": 0})
		if note, _ := out["note"].(string); !strings.Contains(note, "All 6 pages failed") {
			t.Errorf("note = %q, want it to count 6 failed pages", note)
		}
	})
}

const refillE2EPage = `<!DOCTYPE html><html><head><title>Eiffel Tower</title></head><body><article>
<p>The Eiffel Tower is a wrought-iron lattice tower in Paris, France. Construction of the Eiffel Tower began in 1887 and the Eiffel Tower was completed in 1889, in time for the World's Fair. The Eiffel Tower remains one of the most visited monuments in the world.</p>
</article></body></html>`

// refillE2EPath is the URL path of result i. A "scan" route gets a .pdf
// suffix, because the pipeline picks the document parser from the URL.
func refillE2EPath(i int, routes map[int]string) string {
	if routes[i] == "scan" {
		return fmt.Sprintf("/%d.pdf", i)
	}
	return fmt.Sprintf("/%d", i)
}

func buildScannedPDF(t *testing.T) []byte {
	t.Helper()
	c := pdf.NewCreator()
	c.NewPage(612, 792)
	c.NewPage(612, 792)
	data, err := c.Build()
	if err != nil {
		t.Fatalf("building scanned PDF fixture: %v", err)
	}
	return data
}

// refillE2EOrigin serves /1../10 (a "scan" route at /N.pdf). routes overrides a path's behavior ("403",
// "empty", "scan"); every other path serves a readable page. hits counts
// requests per path number.
func refillE2EOrigin(t *testing.T, routes map[int]string, scanPDF []byte) (string, func(int) int32) {
	t.Helper()
	var counts [11]atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i int
		if _, err := fmt.Sscanf(r.URL.Path, "/%d", &i); err != nil || i < 1 || i > 10 || r.URL.Path != refillE2EPath(i, routes) {
			http.NotFound(w, r)
			return
		}
		counts[i].Add(1)
		switch routes[i] {
		case "403":
			w.WriteHeader(http.StatusForbidden)
		case "empty":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body></body></html>"))
		case "scan":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(scanPDF)
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(refillE2EPage))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func(i int) int32 { return counts[i].Load() }
}

func refillE2EPaths(t *testing.T, what string, list any, base string, want ...string) {
	t.Helper()
	items, _ := list.([]any)
	got := make([]string, 0, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		u, _ := m["url"].(string)
		got = append(got, strings.TrimPrefix(u, base))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func refillE2ESummary(t *testing.T, out map[string]any, want map[string]float64) {
	t.Helper()
	summary, ok := out["summary"].(map[string]any)
	if !ok {
		t.Fatalf("no summary in output: %v", out)
	}
	for key, w := range want {
		if summary[key] != w {
			t.Errorf("summary.%s = %v, want %v", key, summary[key], w)
		}
	}
}
