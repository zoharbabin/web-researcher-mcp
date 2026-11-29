package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/razvandimescu/gopdf/pdf"

	"github.com/zoharbabin/web-researcher-mcp/internal/content"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// TestLowQualityDominanceWarning is the #667 regression: assembleCombined
// concatenates per-source content purely by length, with no regard for the
// already-computed per-source quality score, so a single low-quality,
// verbose source can occupy most of the combined output with no signal
// surfaced to the caller. lowQualityDominanceWarning must fire only when a
// source scoring below the threshold accounts for more than half of the
// combined content's length. includedLens is what assembleCombined actually
// contributed per source (post-dedup, post-truncation) — see
// TestLowQualityDominanceWarning_UsesPostTruncationShare below for the case
// this distinction exists to fix.
func TestLowQualityDominanceWarning(t *testing.T) {
	const threshold = 0.4

	t.Run("low-score source dominates the combined output", func(t *testing.T) {
		sources := []sourceOutput{
			{URL: "https://low.example.com/rambling-thread", Scores: &content.QualityScore{Overall: 0.2}},
			{URL: "https://high.example.com/article", Scores: &content.QualityScore{Overall: 0.8}},
		}
		includedLens := []int{700, 300}

		got := lowQualityDominanceWarning(sources, includedLens, threshold)
		if got == "" {
			t.Fatal("expected a non-empty warning when a low-quality source dominates the combined output")
		}
		if !strings.Contains(got, "https://low.example.com/rambling-thread") {
			t.Errorf("expected warning to name the dominant low-quality source's URL, got %q", got)
		}
	})

	t.Run("all sources score above threshold", func(t *testing.T) {
		sources := []sourceOutput{
			{URL: "https://a.example.com", Scores: &content.QualityScore{Overall: 0.5}},
			{URL: "https://b.example.com", Scores: &content.QualityScore{Overall: 0.6}},
		}
		includedLens := []int{700, 300}

		if got := lowQualityDominanceWarning(sources, includedLens, threshold); got != "" {
			t.Errorf("expected no warning when every source scores above threshold, got %q", got)
		}
	})

	t.Run("low-score source but small share", func(t *testing.T) {
		sources := []sourceOutput{
			{URL: "https://low.example.com", Scores: &content.QualityScore{Overall: 0.2}},
			{URL: "https://high.example.com", Scores: &content.QualityScore{Overall: 0.8}},
		}
		includedLens := []int{200, 800}

		if got := lowQualityDominanceWarning(sources, includedLens, threshold); got != "" {
			t.Errorf("expected no warning when the low-quality source's share is under 50%%, got %q", got)
		}
	})
}

// TestLowQualityDominanceWarning_UsesPostTruncationShare is the fix on top of
// #667: a low-quality source's raw (pre-truncation) content can be small next
// to a high-quality source's raw content, so pre-truncation lengths alone
// would say "no dominance" — but if totalMaxLen truncates the high-quality
// source down hard while the low-quality source survives untouched, the
// low-quality source actually dominates the real combined output. The
// warning must fire on the truncated share, not the raw one.
func TestLowQualityDominanceWarning_UsesPostTruncationShare(t *testing.T) {
	sources := []sourceOutput{
		{URL: "https://low.example.com", Scores: &content.QualityScore{Overall: 0.2}},
		{URL: "https://high.example.com", Scores: &content.QualityScore{Overall: 0.8}},
	}
	// Raw: low=200 (20%), high=800 (80%) — would NOT fire on raw lengths.
	// Truncated: low fits whole (200), high gets cut to 100 — low now
	// dominates the actual combined output (200/300 = 67%).
	combinedParts := []string{strings.Repeat("a", 200), strings.Repeat("b", 800)}
	_, includedLens := assembleCombined(combinedParts, false, 300)

	got := lowQualityDominanceWarning(sources, includedLens, 0.4)
	if got == "" {
		t.Fatal("expected a warning based on post-truncation share, got none")
	}
	if !strings.Contains(got, "https://low.example.com") {
		t.Errorf("expected warning to name the low-quality source, got %q", got)
	}
}

// scannedPDFReason is the pipeline's diagnosis for a PDF with pages but no
// text layer. search_and_scrape must pass it through as the failure reason.
const scannedPDFReason = "PDF has 2 pages but no text layer (scanned images). OCR is not supported."

// refillOrigin serves one page per path. Each route value picks the page:
// "ok" (on-topic Eiffel page), "offtopic" (LEGO page), "403", "404",
// "empty" (an empty HTML body, which fails inside the pipeline as
// ErrContent), or "scan" (a 2-page PDF with no text layer, which the
// pipeline returns as a success with empty content). Unknown paths get 404.
// hits reports how many requests a path got. Scrape tiers can fetch a URL
// more than once, so tests only assert hits == 0 for paths that must not be
// tried.
func refillOrigin(t *testing.T, routes map[string]string) (base string, hits func(path string) int32) {
	t.Helper()
	var scan []byte
	counts := make(map[string]*atomic.Int32, len(routes))
	for path, kind := range routes {
		counts[path] = &atomic.Int32{}
		if kind == "scan" && scan == nil {
			c := pdf.NewCreator()
			c.NewPage(612, 792)
			c.NewPage(612, 792)
			data, err := c.Build()
			if err != nil {
				t.Fatalf("building scanned PDF fixture: %v", err)
			}
			scan = data
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		kind, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		counts[r.URL.Path].Add(1)
		switch kind {
		case "ok":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(eiffelPageHTML))
		case "offtopic":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(legoPageHTML))
		case "empty":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body></body></html>"))
		case "scan":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(scan)
		case "403":
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func(path string) int32 {
		c, ok := counts[path]
		if !ok {
			t.Fatalf("hits: unknown path %q", path)
		}
		return c.Load()
	}
}

// refillDeps wires a real pipeline against a local origin. The browser and
// Jina tiers are off so the tests stay local and fast.
func refillDeps(p search.Provider) Dependencies {
	deps := setupTestDeps()
	deps.Search = p
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  4,
		AllowPrivateIPs: true,
		ChromePath:      scraper.ChromeDisabled,
		JinaDisabled:    true,
	})
	return deps
}

// withBase turns paths into full origin URLs.
func withBase(base string, paths ...string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = base + p
	}
	return out
}

// listURLs returns the "url" of each entry in out[key], in order, with the
// origin base cut off so it compares against plain paths.
func listURLs(t *testing.T, out map[string]any, key, base string) []string {
	t.Helper()
	items, _ := out[key].([]any)
	urls := make([]string, 0, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		u, _ := m["url"].(string)
		urls = append(urls, strings.TrimPrefix(u, base))
	}
	return urls
}

func summaryInt(t *testing.T, out map[string]any, key string) int {
	t.Helper()
	summary, ok := out["summary"].(map[string]any)
	if !ok {
		t.Fatalf("no summary in output: %v", out)
	}
	v, ok := summary[key].(float64)
	if !ok {
		t.Fatalf("summary.%s missing or not a number: %v", key, summary[key])
	}
	return int(v)
}

// checkRefillInvariants holds for every search-then-scrape response: the
// output matches the published schema (types and the status enum), and the
// counts agree with each other and with the attempt cap.
func checkRefillInvariants(t *testing.T, out map[string]any, n int) {
	t.Helper()
	assertValidAgainstSchema(t, searchAndScrapeOutputSchema, out)
	scraped := summaryInt(t, out, "urlsScraped")
	failed := summaryInt(t, out, "urlsFailed")
	replaced := summaryInt(t, out, "urlsReplaced")
	failures, _ := out["scrapeFailures"].([]any)
	if scraped > n {
		t.Errorf("urlsScraped %d > num_results %d", scraped, n)
	}
	if replaced > failed || replaced > refillExtra {
		t.Errorf("urlsReplaced %d must be <= urlsFailed %d and <= %d", replaced, failed, refillExtra)
	}
	if failed != len(failures) {
		t.Errorf("urlsFailed %d != len(scrapeFailures) %d", failed, len(failures))
	}
}

func assertPaths(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// failureAt returns scrapeFailures[i]. A shorter list fails the test instead
// of panicking, so one regression does not stop the rest of the package.
func failureAt(t *testing.T, out map[string]any, i int) map[string]any {
	t.Helper()
	failures, _ := out["scrapeFailures"].([]any)
	if i >= len(failures) {
		t.Fatalf("scrapeFailures has %d entries, want at least %d: %v", len(failures), i+1, out["scrapeFailures"])
	}
	m, _ := failures[i].(map[string]any)
	return m
}

func assertUntouched(t *testing.T, hits func(string) int32, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if n := hits(p); n != 0 {
			t.Errorf("%s was fetched %d times, want 0", p, n)
		}
	}
}

// TestSearchAndScrapeRefill_ReplacesFailedPage (#900): with num_results 3 and
// result #2 blocked, the tool delivers #1, #3 and #4 in rank order and still
// reports complete.
func TestSearchAndScrapeRefill_ReplacesFailedPage(t *testing.T) {
	base, hits := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4": "ok", "/5": "ok", "/6": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4", "/5", "/6")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3", "/4"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2"})
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
	if f := failureAt(t, out, 0); f["kind"] != "blocked" {
		t.Errorf("failure kind = %v, want blocked", f["kind"])
	}
	for key, want := range map[string]int{"urlsReplaced": 1, "urlsScraped": 3, "urlsFailed": 1, "urlsSearched": 6} {
		if got := summaryInt(t, out, key); got != want {
			t.Errorf("summary.%s = %d, want %d", key, got, want)
		}
	}
	if _, ok := out["note"]; ok {
		t.Errorf("unexpected note on a complete result: %v", out["note"])
	}
	// The refill wave tries the whole pool (/4-/6) in one go, but only the pages
	// needed are kept and reported.
	for _, path := range []string{"/4", "/5", "/6"} {
		if hits(path) == 0 {
			t.Errorf("%s was not tried: the refill wave must try every unused result", path)
		}
	}
	if got := p.numResults.Load(); got != 6 {
		t.Errorf("provider NumResults = %d, want 6 (num_results + %d)", got, refillExtra)
	}
}

// TestSearchAndScrapeRefill_AllFailCapsAttempts (#900): every page fails, so
// the tool makes exactly num_results + 3 attempts and stops. n=5 with 10
// candidates means a wrong cap (such as 2n) would touch /9 or /10.
func TestSearchAndScrapeRefill_AllFailCapsAttempts(t *testing.T) {
	routes := map[string]string{}
	var paths []string
	for _, p := range []string{"/1", "/2", "/3", "/4", "/5", "/6", "/7", "/8", "/9", "/10"} {
		routes[p] = "403"
		paths = append(paths, p)
	}
	base, hits := refillOrigin(t, routes)
	p := &mockProviderWithURLs{urls: withBase(base, paths...)}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 5})

	checkRefillInvariants(t, out, 5)
	if out["status"] != "failed" {
		t.Errorf("status = %v, want failed", out["status"])
	}
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), paths[:8])
	for key, want := range map[string]int{"urlsFailed": 8, "urlsReplaced": 0, "urlsScraped": 0, "urlsSearched": 10} {
		if got := summaryInt(t, out, key); got != want {
			t.Errorf("summary.%s = %d, want %d", key, got, want)
		}
	}
	assertUntouched(t, hits, "/9", "/10")
	note, _ := out["note"].(string)
	if !strings.Contains(note, "All 8 pages failed") || !strings.Contains(note, issueURL) {
		t.Errorf("note = %q, want it to count 8 failed pages and link %s", note, issueURL)
	}
}

// TestSearchAndScrapeRefill_NoPoolMatchesToday (#900): when the search returns
// only num_results results there is nothing to refill from, and the result is
// the same as before the refill existed.
func TestSearchAndScrapeRefill_NoPoolMatchesToday(t *testing.T) {
	t.Run("one failure is partial", func(t *testing.T) {
		base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok"})
		p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3")}
		out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

		checkRefillInvariants(t, out, 3)
		assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3"})
		if out["status"] != "partial" {
			t.Errorf("status = %v, want partial", out["status"])
		}
		if got := summaryInt(t, out, "urlsReplaced"); got != 0 {
			t.Errorf("urlsReplaced = %d, want 0", got)
		}
		if got := summaryInt(t, out, "urlsFailed"); got != 1 {
			t.Errorf("urlsFailed = %d, want 1", got)
		}
	})
	t.Run("all readable is complete", func(t *testing.T) {
		base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "ok", "/3": "ok"})
		p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3")}
		out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

		checkRefillInvariants(t, out, 3)
		assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/2", "/3"})
		if out["status"] != "complete" {
			t.Errorf("status = %v, want complete", out["status"])
		}
		if _, ok := out["scrapeFailures"]; ok {
			t.Errorf("unexpected scrapeFailures: %v", out["scrapeFailures"])
		}
	})
}

// TestSearchAndScrapeRefill_ShortSearchStatus (#900): when the search returns
// fewer results than num_results, status is judged against the results it
// returned. Every one readable is complete; any failure is partial.
func TestSearchAndScrapeRefill_ShortSearchStatus(t *testing.T) {
	for _, tc := range []struct {
		name, second string
		wantStatus   string
		wantScraped  int
		wantFailed   int
	}{
		{"all readable is complete", "ok", "complete", 2, 0},
		{"one failure is partial", "403", "partial", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": tc.second})
			p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2")}
			out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

			checkRefillInvariants(t, out, 3)
			if out["status"] != tc.wantStatus {
				t.Errorf("status = %v, want %s", out["status"], tc.wantStatus)
			}
			for key, want := range map[string]int{"urlsScraped": tc.wantScraped, "urlsFailed": tc.wantFailed, "urlsSearched": 2, "urlsReplaced": 0} {
				if got := summaryInt(t, out, key); got != want {
					t.Errorf("summary.%s = %d, want %d", key, got, want)
				}
			}
		})
	}
}

// TestSearchAndScrapeRefill_FilterDropNotRefilled (#900): a readable page that
// filter_by_query drops is the caller's choice, not a failure. It is never
// refilled and does not lower status.
func TestSearchAndScrapeRefill_FilterDropNotRefilled(t *testing.T) {
	base, hits := refillOrigin(t, map[string]string{"/1": "ok", "/2": "offtopic", "/3": "ok", "/4": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{
		"query":           "When was the Eiffel Tower completed",
		"num_results":     3,
		"filter_by_query": true,
	})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3"})
	assertUntouched(t, hits, "/4")
	if got := summaryInt(t, out, "urlsScraped"); got != 3 {
		t.Errorf("urlsScraped = %d, want 3 (counted before the filter)", got)
	}
	if got := summaryInt(t, out, "urlsReplaced"); got != 0 {
		t.Errorf("urlsReplaced = %d, want 0", got)
	}
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
	if _, ok := out["scrapeFailures"]; ok {
		t.Errorf("unexpected scrapeFailures: %v", out["scrapeFailures"])
	}
}

// TestSearchAndScrapeRefill_EmptyPagesListedAndRefilled (#900): both kinds of
// empty page are listed as content_empty and replaced. /2 is an empty HTML
// body, which already fails inside the pipeline. /scan.pdf is a PDF with no
// text layer, which the pipeline returns as an empty success: before #900 it
// was dropped with no trace. Its reason keeps the pipeline's diagnosis.
func TestSearchAndScrapeRefill_EmptyPagesListedAndRefilled(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "empty", "/scan.pdf": "scan", "/4": "ok", "/5": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/scan.pdf", "/4", "/5")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/4", "/5"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2", "/scan.pdf"})
	failures, _ := out["scrapeFailures"].([]any)
	for _, f := range failures {
		m, _ := f.(map[string]any)
		if m["kind"] != "content_empty" {
			t.Errorf("%v kind = %v, want content_empty", m["url"], m["kind"])
		}
		if r, _ := m["reason"].(string); r == "" {
			t.Errorf("%v has an empty reason", m["url"])
		}
	}
	if got := failureAt(t, out, 1)["reason"]; got != scannedPDFReason {
		t.Errorf("scanned PDF reason = %v, want %q", got, scannedPDFReason)
	}
	if got := summaryInt(t, out, "urlsReplaced"); got != 2 {
		t.Errorf("urlsReplaced = %d, want 2", got)
	}
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
}

// TestSearchAndScrapeRefill_RefillPageFailsToo: a refill page can fail as
// well (a site that blocks scrapers often ranks twice). The wave tries the whole
// pool, so the next readable page covers the gap. Seen live: reddit twice in the
// top 4 for "rust ownership explained" left a 2-source result.
func TestSearchAndScrapeRefill_RefillPageFailsToo(t *testing.T) {
	base, hits := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4": "403", "/5": "ok", "/6": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4", "/5", "/6")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3", "/5"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2", "/4"})
	if got := summaryInt(t, out, "urlsReplaced"); got != 1 {
		t.Errorf("urlsReplaced = %d, want 1", got)
	}
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
	// /6 was tried with the rest of the pool, but the gap was already covered, so
	// it is in neither list.
	if hits("/6") == 0 {
		t.Errorf("/6 was not tried: the refill wave runs over the whole pool")
	}
}

// TestSearchAndScrapeRefill_TwoFailuresOneRefillFails: two pages fail, and one
// refill page fails too. The whole pool covers both gaps in one wave.
func TestSearchAndScrapeRefill_TwoFailuresOneRefillFails(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "403", "/2": "403", "/3": "ok", "/4": "ok", "/5": "404", "/6": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4", "/5", "/6")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/3", "/4", "/6"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/1", "/2", "/5"})
	if got := summaryInt(t, out, "urlsReplaced"); got != 2 {
		t.Errorf("urlsReplaced = %d, want 2", got)
	}
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
}

// TestSearchAndScrapeRefill_PoolExhaustedIsPartial: when the whole pool still
// cannot cover the gap, the result is partial and lists every failed attempt.
func TestSearchAndScrapeRefill_PoolExhaustedIsPartial(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "403", "/2": "403", "/3": "ok", "/4": "403", "/5": "404", "/6": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4", "/5", "/6")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/3", "/6"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/1", "/2", "/4", "/5"})
	if got := summaryInt(t, out, "urlsReplaced"); got != 1 {
		t.Errorf("urlsReplaced = %d, want 1", got)
	}
	if out["status"] != "partial" {
		t.Errorf("status = %v, want partial", out["status"])
	}
}

// TestSearchAndScrapeRefill_EmptyRefillNotReplaced (#900): a refill that
// scrapes as an empty success (a scanned PDF at a .pdf URL, which the
// pipeline needs to pick the PDF parser) is listed as content_empty, is
// not counted in urlsReplaced, and is not refilled again.
func TestSearchAndScrapeRefill_EmptyRefillNotReplaced(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4.pdf": "scan"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4.pdf")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2", "/4.pdf"})
	if f := failureAt(t, out, 1); f["reason"] != scannedPDFReason {
		t.Errorf("/4.pdf reason = %v, want %q (an empty success, not a pipeline error)", f["reason"], scannedPDFReason)
	} else if f["kind"] != "content_empty" {
		t.Errorf("/4.pdf kind = %v, want content_empty", f["kind"])
	}
	if got := summaryInt(t, out, "urlsReplaced"); got != 0 {
		t.Errorf("urlsReplaced = %d, want 0", got)
	}
	if out["status"] != "partial" {
		t.Errorf("status = %v, want partial", out["status"])
	}
}

// TestSearchAndScrapeRefill_EmptyRefillCoveredByNext: an empty refill page is
// listed, and the next readable page in the pool covers the gap.
func TestSearchAndScrapeRefill_EmptyRefillCoveredByNext(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4.pdf": "scan", "/5": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4.pdf", "/5")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3", "/5"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2", "/4.pdf"})
	if got := summaryInt(t, out, "urlsReplaced"); got != 1 {
		t.Errorf("urlsReplaced = %d, want 1", got)
	}
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
}

// TestSearchAndScrapeRefill_DuplicateURLNotRetried (#900): a URL the search
// returns twice is tried once, so a refill never repeats a failed page.
func TestSearchAndScrapeRefill_DuplicateURLNotRetried(t *testing.T) {
	base, hits := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/2", "/3", "/4")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 2})

	checkRefillInvariants(t, out, 2)
	assertPaths(t, "sources", listURLs(t, out, "sources", base), []string{"/1", "/3"})
	assertPaths(t, "scrapeFailures", listURLs(t, out, "scrapeFailures", base), []string{"/2"})
	if got := summaryInt(t, out, "urlsSearched"); got != 5 {
		t.Errorf("urlsSearched = %d, want 5 (raw search count)", got)
	}
	// /2 appears once in scrapeFailures above, so the duplicate was not retried.
	// /4 is tried by the refill wave and dropped, because /3 covered the gap.
	if hits("/4") == 0 {
		t.Errorf("/4 was not tried by the refill wave")
	}
}

// TestSearchAndScrapeRefill_DuplicateURLsStatus (#900): status is judged
// against unique result URLs. The search returns 5 results but only 2 unique
// URLs, so 2 readable pages is complete even with num_results 3.
func TestSearchAndScrapeRefill_DuplicateURLsStatus(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/1", "/1", "/1", "/2")}
	out := callToolJSON(t, refillDeps(p), "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3})

	checkRefillInvariants(t, out, 3)
	if out["status"] != "complete" {
		t.Errorf("status = %v, want complete", out["status"])
	}
	for key, want := range map[string]int{"urlsScraped": 2, "urlsSearched": 5, "urlsFailed": 0} {
		if got := summaryInt(t, out, key); got != want {
			t.Errorf("summary.%s = %d, want %d", key, got, want)
		}
	}
}

// TestSearchAndScrapeRefill_AsksForExtraResults (#900): the search is asked
// for num_results + 3, after the 1-10 clamp.
func TestSearchAndScrapeRefill_AsksForExtraResults(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1")}
	deps := refillDeps(p)
	for _, tc := range []struct {
		args map[string]any
		want int32
	}{
		{map[string]any{"query": "Eiffel Tower"}, 6},
		{map[string]any{"query": "Eiffel Tower", "num_results": 5}, 8},
		{map[string]any{"query": "Eiffel Tower", "num_results": 50}, 13},
	} {
		out := callToolJSON(t, deps, "search_and_scrape", tc.args)
		checkRefillInvariants(t, out, 10)
		if got := p.numResults.Load(); got != tc.want {
			t.Errorf("args %v: provider NumResults = %d, want %d", tc.args, got, tc.want)
		}
	}
}

// TestScrapeWithRefill_RefillRunsInParallel (#900): the refill wave scrapes
// its pages at the same time, so it adds one scrape wait, not one per page.
// /1-/3 fail fast and /4-/6 are slow refills. Each slow page holds its request
// open, and the test checks that all three refill pages were in flight at once.
func TestScrapeWithRefill_RefillRunsInParallel(t *testing.T) {
	const slowPages = 3
	var (
		mu       sync.Mutex
		inFlight = map[string]int{}
		peak     int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1", "/2", "/3":
			w.WriteHeader(http.StatusForbidden)
		case "/4", "/5", "/6":
			mu.Lock()
			inFlight[r.URL.Path]++
			if len(inFlight) > peak {
				peak = len(inFlight)
			}
			mu.Unlock()
			time.Sleep(300 * time.Millisecond)
			mu.Lock()
			if inFlight[r.URL.Path]--; inFlight[r.URL.Path] == 0 {
				delete(inFlight, r.URL.Path)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(eiffelPageHTML))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var candidates []search.SearchResult
	for _, u := range withBase(srv.URL, "/1", "/2", "/3", "/4", "/5", "/6") {
		candidates = append(candidates, search.SearchResult{URL: u})
	}

	results, replaced := scrapeWithRefill(context.Background(), refillDeps(nil), candidates, 3, 50000)
	if replaced != slowPages {
		t.Fatalf("replaced = %d, want %d (results: %+v)", replaced, slowPages, results)
	}
	mu.Lock()
	defer mu.Unlock()
	if peak != slowPages {
		t.Errorf("peak refill pages in flight = %d, want %d: the refill wave must run in parallel", peak, slowPages)
	}
}

// TestScrapeWithRefill_CanceledContextSkipsRefill (#900): once the caller has
// gone away, the refill wave is skipped so it does not use scrape slots.
func TestScrapeWithRefill_CanceledContextSkipsRefill(t *testing.T) {
	routes := map[string]string{"/1": "ok", "/2": "ok", "/3": "ok", "/4": "ok", "/5": "ok", "/6": "ok"}
	base, hits := refillOrigin(t, routes)
	var candidates []search.SearchResult
	for _, u := range withBase(base, "/1", "/2", "/3", "/4", "/5", "/6") {
		candidates = append(candidates, search.SearchResult{URL: u})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	results, replaced := scrapeWithRefill(ctx, refillDeps(nil), candidates, 3, 50000)
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3 (no refill wave)", len(results))
	}
	for _, r := range results {
		if r.err == nil {
			t.Errorf("%s: want an error from the canceled context", r.url)
		}
	}
	if replaced != 0 {
		t.Errorf("replaced = %d, want 0", replaced)
	}
	assertUntouched(t, hits, "/4", "/5", "/6")
}

func TestScrapeCandidates(t *testing.T) {
	t.Parallel()
	res := func(urls ...string) []search.SearchResult {
		out := make([]search.SearchResult, 0, len(urls))
		for _, u := range urls {
			out = append(out, search.SearchResult{URL: u, Title: "t-" + u})
		}
		return out
	}
	tests := []struct {
		name  string
		in    []search.SearchResult
		limit int
		want  []string
	}{
		{"empty input", nil, 6, []string{}},
		{"below the cap", res("a", "b"), 6, []string{"a", "b"}},
		{"at the cap", res("a", "b", "c"), 3, []string{"a", "b", "c"}},
		{"above the cap", res("a", "b", "c", "d"), 2, []string{"a", "b"}},
		{"duplicates dropped, order kept", res("a", "b", "a", "c", "b", "d"), 6, []string{"a", "b", "c", "d"}},
		{"duplicates do not use the cap", res("a", "a", "a", "b", "c"), 2, []string{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := scrapeCandidates(tt.in, tt.limit)
			urls := make([]string, 0, len(got))
			for _, r := range got {
				urls = append(urls, r.URL)
				if r.Title != "t-"+r.URL {
					t.Errorf("%s: first entry must be kept whole, got title %q", r.URL, r.Title)
				}
			}
			if !reflect.DeepEqual(urls, tt.want) {
				t.Errorf("scrapeCandidates = %v, want %v", urls, tt.want)
			}
		})
	}
}

// TestBuildSourcesStructured_EmptyContentIsFailure (#900): an empty success is
// a content_empty failure, with the documented mapping. A PDF keeps the
// pipeline's diagnosis as its reason.
func TestBuildSourcesStructured_EmptyContentIsFailure(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("The Eiffel Tower was completed in 1889. ", 20)
	results := []scrapeResult{
		{url: "https://a.example.com", cType: "html"},
		{url: "https://b.example.com", content: text, cType: "html", wordCount: content.WordCount(text)},
		{url: "https://c.example.com/scan.pdf", cType: "pdf", sparsityWarning: scannedPDFReason},
	}
	sources, _, scraped, _, failures := buildSourcesStructured(results, "Eiffel Tower", "", false)
	if scraped != 1 || len(sources) != 1 || sources[0].URL != "https://b.example.com" {
		t.Fatalf("scraped = %d, sources = %v, want only b.example.com", scraped, sources)
	}
	if len(failures) != 2 {
		t.Fatalf("got %d failures, want 2: %+v", len(failures), failures)
	}
	wantReasons := []string{"the page had no readable text after cleanup", scannedPDFReason}
	for i, f := range failures {
		if f.URL != results[[]int{0, 2}[i]].url {
			t.Errorf("failure %d URL = %s", i, f.URL)
		}
		if f.Kind != string(ErrKindContentEmpty) || !f.Retryable || f.SuggestedAction != ActionReportBug {
			t.Errorf("failure %d = %+v, want content_empty, retryable, report_bug", i, f)
		}
		if f.Reason != wantReasons[i] {
			t.Errorf("failure %d reason = %q, want %q", i, f.Reason, wantReasons[i])
		}
	}
}

// TestScrapeWithRefill_CoveredGapCancelsSlowTail: once the readable pages at
// the front of the pool cover the gap, pages still running are cancelled, so a
// slow page ranked after the cover neither delays the call nor keeps a scrape
// slot. /2 fails, /4 is the fast cover, /5 and /6 hang until cancelled.
func TestScrapeWithRefill_CoveredGapCancelsSlowTail(t *testing.T) {
	const slowFor = 6 * time.Second
	var started, canceled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/2":
			w.WriteHeader(http.StatusForbidden)
		case "/5", "/6":
			started.Add(1)
			select {
			case <-r.Context().Done():
				canceled.Add(1)
			case <-time.After(slowFor):
			}
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(eiffelPageHTML))
		}
	}))
	t.Cleanup(srv.Close)
	var candidates []search.SearchResult
	for _, u := range withBase(srv.URL, "/1", "/2", "/3", "/4", "/5", "/6") {
		candidates = append(candidates, search.SearchResult{URL: u})
	}

	start := time.Now()
	results, replaced := scrapeWithRefill(context.Background(), refillDeps(nil), candidates, 3, 50000)
	if elapsed := time.Since(start); elapsed > slowFor/2 {
		t.Errorf("took %v: the call waited for the slow pages it did not need", elapsed)
	}
	if replaced != 1 || len(results) != 4 {
		t.Fatalf("replaced = %d, kept = %d results, want 1 and 4 (3 first-wave + /4)", replaced, len(results))
	}
	if !strings.HasSuffix(results[3].url, "/4") || results[3].unreadable() {
		t.Errorf("last kept result = %s (unreadable=%v), want readable /4", results[3].url, results[3].unreadable())
	}
	// The slow requests must see their context cancelled, not run to the end.
	deadline := time.Now().Add(3 * time.Second)
	for canceled.Load() < started.Load() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if canceled.Load() != started.Load() {
		t.Errorf("slow requests started = %d, cancelled = %d, want all cancelled", started.Load(), canceled.Load())
	}
}
