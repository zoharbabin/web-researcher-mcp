package tools

import (
	"strings"
	"testing"
)

// search_and_scrape flags each paywalled preview and adds one batch loginHint.
func TestSearchAndScrapeFlagsPaywallPreviews(t *testing.T) {
	e := newVaultEnv(t)
	e.deps.CookieCapturer.WithAttacher(failAttacher{}) // STDIO hint wording
	useFakeDNS(t, "www.example-news.com", "www.other-news.com")
	preview := articleSite(t, "www.example-news.com", 40, ldPaywalled)
	free := articleSite(t, "www.other-news.com", 40, ldFree)
	long := articleSite(t, "www.other-news.com", 800, ldPaywalled)
	e.deps.Search = &mockProviderWithURLs{urls: []string{free, preview, long}}

	out := callToolJSON(t, e.deps, "search_and_scrape", map[string]any{"query": "markets", "num_results": 3})
	assertValidAgainstSchema(t, searchAndScrapeOutputSchema, out)
	flagged := map[string]bool{}
	for _, s := range out["sources"].([]any) {
		m := s.(map[string]any)
		flagged[m["url"].(string)] = m["paywallSuspected"] == true
	}
	if len(flagged) != 3 || flagged[free] || !flagged[preview] || flagged[long] {
		t.Fatalf("want only the short paywalled source flagged, got %v", flagged)
	}
	hint, _ := out["loginHint"].(string)
	if !strings.Contains(hint, "site_login") || !strings.Contains(hint, "example-news.com") {
		t.Fatalf("loginHint must name site_login and the flagged site: %q", hint)
	}

	// Nothing flagged: no flag, no hint.
	e.deps.Search = &mockProviderWithURLs{urls: []string{free, long}}
	out = callToolJSON(t, e.deps, "search_and_scrape", map[string]any{"query": "markets", "num_results": 2})
	if _, ok := out["loginHint"]; ok {
		t.Fatalf("no source is a preview, loginHint must be absent: %v", out["loginHint"])
	}
	for _, s := range out["sources"].([]any) {
		if _, ok := s.(map[string]any)["paywallSuspected"]; ok {
			t.Fatalf("paywallSuspected must be omitted when false: %v", s)
		}
	}
}

// Without site_login there is no hint to give; the per-source flag stays, as in
// scrape_page.
func TestSearchAndScrapePaywallWithoutSiteLogin(t *testing.T) {
	e := newVaultEnv(t)
	e.deps.CookieVault, e.deps.CookieCapturer = nil, nil
	useFakeDNS(t, "www.example-news.com")
	preview := articleSite(t, "www.example-news.com", 40, ldPaywalled)
	e.deps.Search = &mockProviderWithURLs{urls: []string{preview}}

	out := callToolJSON(t, e.deps, "search_and_scrape", map[string]any{"query": "markets", "num_results": 1})
	src := out["sources"].([]any)[0].(map[string]any)
	if src["paywallSuspected"] != true {
		t.Fatalf("the flag must not depend on site_login: %v", src)
	}
	if _, ok := out["loginHint"]; ok {
		t.Fatalf("without site_login the hint must be absent: %v", out["loginHint"])
	}
}
