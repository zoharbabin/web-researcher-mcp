//go:build live

// Live eval for the search_and_scrape refill (#900). Run with:
//
//	go test -tags=live -count=1 -v -run TestSearchAndScrapeRefill_Live ./internal/tools/
//
// This is not the production tier ladder. TestMain in tools_test.go runs for
// every test binary in this package, including -tags=live: it stubs the Jina
// Reader tier to return empty content and installs a fake DNS resolver (which
// forwards real names to the system resolver). The browser tier is also off
// here. So the eval measures the refill logic against real pages and real
// network faults, through the markdown, stealth and HTML tiers only.
//
// Small length caps keep the response under the large-result link threshold,
// so the summary comes back inline. Each subtest logs processingTimeMs, so the cost of the refill wave is
// measured, not guessed.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// liveRefillDeps uses the real pipeline with real-host SSRF rules.
func liveRefillDeps(p search.Provider) Dependencies {
	deps := setupTestDeps()
	deps.Search = p
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{MaxConcurrency: 5, ChromePath: scraper.ChromeDisabled})
	return deps
}

// callLiveSearchAndScrape is callToolJSON with a skip, not a failure, when the
// search provider is rate limited or unreachable.
func callLiveSearchAndScrape(t *testing.T, deps Dependencies, args map[string]any) map[string]any {
	t.Helper()
	ctx := context.Background()
	session := connectTestClient(ctx, t, createTestServer(deps))
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search_and_scrape", Arguments: args})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		if strings.Contains(text, "rate_limited") || strings.Contains(text, "upstream") {
			t.Skipf("search provider unavailable: %s", text)
		}
		t.Fatalf("search_and_scrape returned an error: %s", text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("parse output: %v", err)
	}
	return out
}

// checkLiveStatusRule checks status against the documented rule.
func checkLiveStatusRule(t *testing.T, out map[string]any, n, candidates int) {
	t.Helper()
	scraped := summaryInt(t, out, "urlsScraped")
	want := "complete"
	switch {
	case scraped == 0:
		want = "failed"
	case scraped < min(n, candidates):
		want = "partial"
	}
	if out["status"] != want {
		t.Errorf("status = %v, want %s (urlsScraped %d, num_results %d, candidates %d)", out["status"], want, scraped, n, candidates)
	}
}

// checkLiveStatusOneWay checks the parts of the status rule that hold when
// the test can't count unique candidates. A real provider can repeat URLs, and
// the handler judges status on the deduped list, not on urlsSearched.
func checkLiveStatusOneWay(t *testing.T, out map[string]any, n int) {
	t.Helper()
	scraped := summaryInt(t, out, "urlsScraped")
	switch status := out["status"]; {
	case scraped == 0 && status != "failed":
		t.Errorf("status = %v, want failed (urlsScraped 0)", status)
	case scraped == n && status != "complete":
		t.Errorf("status = %v, want complete (urlsScraped %d == num_results)", status, n)
	case scraped > 0 && status == "failed":
		t.Errorf("status = failed, but urlsScraped is %d", scraped)
	}
}

func logLiveRefill(t *testing.T, out map[string]any) {
	t.Helper()
	summary, _ := out["summary"].(map[string]any)
	t.Logf("status=%v urlsSearched=%v urlsScraped=%v urlsFailed=%v urlsReplaced=%v processingTimeMs=%v",
		out["status"], summary["urlsSearched"], summary["urlsScraped"], summary["urlsFailed"], summary["urlsReplaced"], summary["processingTimeMs"])
	t.Logf("sources: %v", listURLs(t, out, "sources", ""))
	if fs, ok := out["scrapeFailures"].([]any); ok {
		for _, f := range fs {
			m, _ := f.(map[string]any)
			t.Logf("failure: %v kind=%v reason=%v", m["url"], m["kind"], m["reason"])
		}
	}
}

func TestSearchAndScrapeRefill_Live(t *testing.T) {
	t.Run("known_dead_link_replaced", func(t *testing.T) {
		lookupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := net.DefaultResolver.LookupHost(lookupCtx, "en.wikipedia.org"); err != nil {
			t.Skipf("DNS unavailable: %v", err)
		}
		// .invalid never resolves (RFC 2606), so it must fail as not_found.
		const dead = "https://refill-900.invalid/"
		urls := []string{
			"https://en.wikipedia.org/wiki/CRISPR",
			dead,
			"https://en.wikipedia.org/wiki/DNA",
			"https://en.wikipedia.org/wiki/HTTP",
			"https://en.wikipedia.org/wiki/Go_(programming_language)",
			"https://en.wikipedia.org/wiki/Python_(programming_language)",
		}
		out := callLiveSearchAndScrape(t, liveRefillDeps(&mockProviderWithURLs{urls: urls}), map[string]any{"query": "CRISPR DNA", "num_results": 3, "max_length_per_source": 1500, "total_max_length": 3000})
		logLiveRefill(t, out)

		checkRefillInvariants(t, out, 3)
		checkLiveStatusRule(t, out, 3, len(urls))
		var deadKind any = "missing"
		for _, f := range out["scrapeFailures"].([]any) {
			if m := f.(map[string]any); m["url"] == dead {
				deadKind = m["kind"]
			}
		}
		// NXDOMAIN maps to not_found (#674). network here would be a regression.
		if deadKind != "not_found" {
			t.Errorf("%s failure kind = %v, want not_found", dead, deadKind)
		}
		if got := summaryInt(t, out, "urlsReplaced"); got < 1 {
			t.Errorf("urlsReplaced = %d, want >= 1", got)
		}
		// Sources keep candidate order.
		rank := map[string]int{}
		for i, u := range urls {
			rank[u] = i
		}
		prev := -1
		for _, u := range listURLs(t, out, "sources", "") {
			if rank[u] <= prev {
				t.Errorf("sources out of rank order: %v", listURLs(t, out, "sources", ""))
				break
			}
			prev = rank[u]
		}
	})

	t.Run("real_provider_invariants", func(t *testing.T) {
		provider, _ := newRelevanceEvalProvider(t)
		out := callLiveSearchAndScrape(t, liveRefillDeps(provider), map[string]any{"query": "CRISPR gene editing", "num_results": 5, "max_length_per_source": 1500, "total_max_length": 3000})
		logLiveRefill(t, out)

		checkRefillInvariants(t, out, 5)
		checkLiveStatusOneWay(t, out, 5)
	})
}

// refillEvalQueries are varied on purpose: encyclopedic, news, technical,
// health, finance, a niche query, and a how-to.
var refillEvalQueries = []string{
	"how does CRISPR gene editing work",
	"Eiffel Tower construction history",
	"golang context cancellation best practices",
	"symptoms of vitamin D deficiency",
	"how do index funds work",
	"James Webb Space Telescope latest discoveries",
	"sourdough starter troubleshooting",
	"kubernetes pod disruption budget explained",
	"history of the printing press",
	"best practices for password managers",
	"PostgreSQL vacuum autovacuum tuning",
	"how do vaccines train the immune system",
}

// TestSearchAndScrapeRefill_LiveEval runs search_and_scrape with
// num_results=3 on the keyless DuckDuckGo provider and prints one row per
// query. It needs real network access and skips when DuckDuckGo is
// unreachable or throttles most queries. Pass: delivered is never above 3, and
// is exactly 3 on at least 80% of the queries that got search results.
//
// The control is the baseline: delivered minus replaced is what the tool would
// have returned with no refill. The refill check looks only at queries with at
// least one failed page (urlsFailed > 0) and a refill pool (urlsSearched >
// 3): on at least 80% of them the refill must bring delivered back to 3. The
// test skips, not passes, when no query needed a refill, since then it showed
// nothing about the refill.
func TestSearchAndScrapeRefill_LiveEval(t *testing.T) {
	lookupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := net.DefaultResolver.LookupHost(lookupCtx, "www.wikipedia.org"); err != nil {
		t.Skipf("DNS unavailable: %v", err)
	}
	// Google Custom Search when it is configured, else keyless DuckDuckGo, like
	// the other live evals. DuckDuckGo throttles most queries from some networks,
	// and this eval then skips.
	provider, pause := newRelevanceEvalProvider(t)
	if _, ok := provider.(*search.DuckDuckGoProvider); ok {
		// The shared helper's breaker opens after 5 throttled queries and would
		// fail the rest of the run. Ride out DuckDuckGo throttling instead.
		provider = search.NewDuckDuckGoProvider(search.Deps{
			HTTPClient: &http.Client{Timeout: 30 * time.Second},
			Breaker:    circuit.New(circuit.Config{FailureThreshold: 50, ResetTimeout: 60}),
		})
	}
	deps := liveRefillDeps(provider)
	ctx := context.Background()
	session := connectTestClient(ctx, t, createTestServer(deps))
	defer session.Close()

	const n = 3
	type row struct {
		query                         string
		searched, delivered, replaced int
		failed                        int
		kinds                         []string
		status                        string
		ms                            float64
	}
	var rows []row
	skipped := 0
	for i, q := range refillEvalQueries {
		if i > 0 {
			time.Sleep(pause) // DuckDuckGo throttles faster polling
		}
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search_and_scrape", Arguments: map[string]any{
			"query": q, "num_results": n, "max_length_per_source": 1500, "total_max_length": 3000,
		}})
		if err != nil {
			t.Fatalf("CallTool(%q): %v", q, err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if res.IsError {
			skipped++
			t.Logf("search error, query excluded: %q: %.120s", q, text)
			continue
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("parse output for %q: %v", q, err)
		}
		if summaryInt(t, out, "urlsSearched") == 0 {
			skipped++
			t.Logf("search returned no results, query excluded: %q", q)
			continue
		}
		checkRefillInvariants(t, out, n)
		summary, _ := out["summary"].(map[string]any)
		r := row{
			query:     q,
			searched:  summaryInt(t, out, "urlsSearched"),
			delivered: len(listURLs(t, out, "sources", "")),
			replaced:  summaryInt(t, out, "urlsReplaced"),
			failed:    summaryInt(t, out, "urlsFailed"),
			status:    fmt.Sprint(out["status"]),
		}
		r.ms, _ = summary["processingTimeMs"].(float64)
		if fs, ok := out["scrapeFailures"].([]any); ok {
			for _, f := range fs {
				m, _ := f.(map[string]any)
				r.kinds = append(r.kinds, fmt.Sprint(m["kind"]))
			}
		}
		rows = append(rows, r)
	}
	if len(rows) < 8 {
		t.Skipf("only %d of %d queries got search results (DuckDuckGo throttling), too few to judge", len(rows), len(refillEvalQueries))
	}

	full, baselineFull := 0, 0
	needed, recovered := 0, 0
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-48s %8s %9s %8s %8s %6s %-8s %7s  %s\n", "query", "searched", "delivered", "baseline", "replaced", "failed", "status", "ms", "failure kinds")
	for _, r := range rows {
		baseline := r.delivered - r.replaced
		fmt.Fprintf(&b, "%-48.48s %8d %9d %8d %8d %6d %-8s %7.0f  %s\n", r.query, r.searched, r.delivered, baseline, r.replaced, r.failed, r.status, r.ms, strings.Join(r.kinds, ","))
		if r.delivered > n {
			t.Errorf("%q delivered %d, want at most %d", r.query, r.delivered, n)
		}
		if r.delivered == n {
			full++
		}
		if baseline == n {
			baselineFull++
		}
		if r.failed > 0 && r.searched > n {
			needed++
			if r.delivered == n {
				recovered++
			}
		}
	}
	pct := func(a, b int) float64 { return 100 * float64(a) / float64(b) }
	fmt.Fprintf(&b, "delivered == %d on %d of %d queries (%.0f%%), baseline without refill %d of %d (%.0f%%), %d excluded\n",
		n, full, len(rows), pct(full, len(rows)), baselineFull, len(rows), pct(baselineFull, len(rows)), skipped)
	fmt.Fprintf(&b, "refill recovered %d of %d queries with a failed page and a refill pool\n", recovered, needed)
	t.Log(b.String())
	if float64(full) < 0.8*float64(len(rows)) {
		t.Errorf("delivered == %d on only %d of %d queries, want at least 80%%", n, full, len(rows))
	}
	if needed == 0 {
		t.Skip("no query had a failed page with a refill pool, so this run did not exercise the refill")
	}
	if float64(recovered) < 0.8*float64(needed) {
		t.Errorf("refill recovered only %d of %d queries with a failed page, want at least 80%%", recovered, needed)
	}
}
