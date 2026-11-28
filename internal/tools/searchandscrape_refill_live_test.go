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
	"net"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
		checkLiveStatusRule(t, out, 5, min(summaryInt(t, out, "urlsSearched"), 5+refillExtra))
	})
}
