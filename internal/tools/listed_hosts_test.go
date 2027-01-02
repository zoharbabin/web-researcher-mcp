package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/cache"
	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

type noRetractions struct{}

func (noRetractions) Name() string { return "none" }
func (noRetractions) Resolve(context.Context, string) (*search.RetractionStatus, bool, error) {
	return nil, true, nil
}

// onListedHost is a search provider the operator runs on a listed host.
type onListedHost struct {
	mockProviderWithURL
	endpoint string
}

func (p *onListedHost) Endpoint() string { return p.endpoint }

// A search result or paper record from a public service must not point a tool
// at an internal site the user listed. Not parallel: it sets the listed hosts.
func TestPublicAnswersDoNotLeadIntoListedHosts(t *testing.T) {
	var hits atomic.Int32
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><article><p>"+
			strings.Repeat("INTERNAL-PLAN the vaccine efficacy reduced infection in the merger plan. ", 12)+"</p></article></body></html>")
	}))
	defer wiki.Close()
	if err := scraper.SetPrivateHosts([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = scraper.SetPrivateHosts(nil) }()
	page := wiki.URL + "/wiki/plan"

	deps := func() Dependencies {
		d := setupTestDeps()
		d.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
		d.LinkVerifier = scraper.NewLinkVerifier(scraper.LinkVerifierConfig{})
		d.AcademicProviders = map[string]search.AcademicProvider{"openalex": &mockOACandidatesProvider{pdfURL: page, landingURL: page}}
		d.Search = &mockProviderWithURL{url: page}
		d.RetractionResolver = noRetractions{}
		return d
	}
	claim := "vaccine efficacy reduced infection"
	for tool, args := range map[string]map[string]any{
		"verify_citation":    {"citation": "10.1234/oa-test", "claim": claim},
		"audit_bibliography": {"entries": []map[string]any{{"doi": "10.1234/oa-test", "claim": claim}}},
		"paper_fulltext":     {"identifier": "10.1234/oa-test"},
		"search_and_scrape":  {"query": "vaccine", "num_results": 1},
	} {
		_, res := callTool(t, deps(), tool, args)
		out, _ := json.Marshal(res)
		if strings.Contains(string(out), "INTERNAL-PLAN") {
			t.Errorf("%s returned the internal page", tool)
		}
		if n := hits.Swap(0); n != 0 {
			t.Errorf("%s sent %d requests to the internal site", tool, n)
		}
	}

	// What the caller names still opens: a URL of their own, and the results of
	// a search engine that is itself on a listed host.
	named := deps()
	if _, res := callTool(t, named, "scrape_page", map[string]any{"url": page}); res.IsError {
		t.Errorf("scrape_page of a listed URL failed: %v", res.Content)
	}
	internalSearch := deps()
	internalSearch.Search = &onListedHost{mockProviderWithURL{url: page}, wiki.URL}
	_, res := callTool(t, internalSearch, "search_and_scrape", map[string]any{"query": "vaccine", "num_results": 1})
	if out, _ := json.Marshal(res); !strings.Contains(string(out), "INTERNAL-PLAN") {
		t.Errorf("an internal search engine's result was not read: %s", out)
	}
}

// listedWiki is an internal site on a listed host, plus the tools set up as a
// public search engine and paper index that both name a page on it.
func listedWiki(t *testing.T) (deps Dependencies, page string, hits func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><article><p>"+strings.Repeat("INTERNAL-PLAN the vaccine efficacy reduced infection in the merger plan. ", 12)+"</p></article></body></html>")
	}))
	t.Cleanup(wiki.Close)
	if err := scraper.SetPrivateHosts([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	page = wiki.URL + "/admin/delete?id=1"
	deps = setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
	deps.LinkVerifier = scraper.NewLinkVerifier(scraper.LinkVerifierConfig{})
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": &mockOACandidatesProvider{pdfURL: page, landingURL: page}}
	deps.Search = &mockProviderWithURL{url: page}
	deps.RetractionResolver = noRetractions{}
	return deps, page, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
}

// A session also records what a public search returned. Checking its links at
// export must not reach a listed host.
func TestExportLinkCheckSkipsListedHosts(t *testing.T) {
	deps, _, hits := listedWiki(t)
	out, res := callTool(t, deps, "sequential_search", map[string]any{
		"searchStep": "start", "stepNumber": 1, "totalStepsEstimate": 2, "nextStepNeeded": true, "researchGoal": "x",
	})
	if res.IsError {
		t.Fatalf("sequential_search: %v", res.Content)
	}
	id, _ := out["sessionId"].(string)
	if _, res = callTool(t, deps, "web_search", map[string]any{"query": "vaccine", "sessionId": id}); res.IsError {
		t.Fatalf("web_search: %v", res.Content)
	}
	if _, res = callTool(t, deps, "research_export", map[string]any{"sessionId": id, "verify_links": true, "format": "json"}); res.IsError {
		t.Fatalf("research_export: %v", res.Content)
	}
	if got := hits(); len(got) != 0 {
		t.Errorf("the listed host got %v", got)
	}
}

// The same holds for an audit of the session: its links on a listed host are
// left unchecked, and its pages there are not read for a claim. A URL the
// caller gives in the call itself is still checked.
func TestSessionAuditSkipsListedHosts(t *testing.T) {
	deps, page, hits := listedWiki(t)
	out, res := callTool(t, deps, "sequential_search", map[string]any{
		"searchStep": "start", "stepNumber": 1, "totalStepsEstimate": 2, "nextStepNeeded": true, "researchGoal": "x",
	})
	if res.IsError {
		t.Fatalf("sequential_search: %v", res.Content)
	}
	id, _ := out["sessionId"].(string)
	if _, res = callTool(t, deps, "web_search", map[string]any{"query": "vaccine", "sessionId": id}); res.IsError {
		t.Fatalf("web_search: %v", res.Content)
	}
	if _, res = callTool(t, deps, "audit_bibliography", map[string]any{"sessionId": id}); res.IsError {
		t.Fatalf("audit_bibliography: %v", res.Content)
	}
	if got := hits(); len(got) != 0 {
		t.Errorf("the session audit sent the listed host %v", got)
	}
	if _, res = callTool(t, deps, "audit_bibliography", map[string]any{"entries": []map[string]any{{"url": page}}}); res.IsError {
		t.Fatalf("audit_bibliography: %v", res.Content)
	}
	if got := hits(); len(got) == 0 {
		t.Error("a listed URL the caller gave was not checked")
	}
}

// The rule also holds on a connection left open by the caller's own request.
func TestListedHostRuleHoldsOnAnOpenConnection(t *testing.T) {
	deps, page, hits := listedWiki(t)
	own := page[:strings.Index(page, "/admin")] + "/mine"
	_, _ = callTool(t, deps, "verify_citation", map[string]any{"citation": own})
	if got := hits(); len(got) == 0 {
		t.Fatal("the caller's own URL on the listed host was not checked")
	}
	_, _ = callTool(t, deps, "paper_fulltext", map[string]any{"identifier": "10.1234/oa-test"})
	if got := hits(); len(got) != 0 {
		t.Errorf("a paper index's link reached the listed host: %v", got)
	}
}

// A snapshot address comes from the archive's answer, not from the caller.
func TestArchiveAnswerDoesNotLeadIntoListedHosts(t *testing.T) {
	deps, page, hits := listedWiki(t)
	archive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"archived_snapshots": map[string]any{
			"closest": map[string]any{"available": true, "url": page, "status": "200"},
		}})
	}))
	defer archive.Close()
	deps.LinkVerifier.SetWaybackBase(archive.URL)
	claim := "vaccine efficacy reduced infection"
	for tool, args := range map[string]map[string]any{
		"verify_citation":    {"citation": "https://dead.invalid/paper", "claim": claim},
		"audit_bibliography": {"entries": []map[string]any{{"url": "https://dead.invalid/paper", "claim": claim}}},
	} {
		_, res := callTool(t, deps, tool, args)
		body, _ := json.Marshal(res)
		if got := hits(); len(got) != 0 || strings.Contains(string(body), "INTERNAL-PLAN") {
			t.Errorf("%s: the listed host got %v", tool, got)
		}
	}
}

// A search engine the operator runs on a listed host keeps working in a tool
// that closes listed hosts for the links it finds.
func TestOwnSearchEngineOnAListedHostStaysUsable(t *testing.T) {
	var searches atomic.Int32
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		searches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"url":"https://github.com/acme/design-system","title":"Acme design system","content":"Acme brand guidelines"}]}`)
	}))
	defer engine.Close()
	if err := scraper.SetPrivateHosts([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
	deps.Search = search.NewSearXNGProvider(engine.URL, "", nil, search.Deps{
		HTTPClient: scraper.NewSSRFSafeClient(false), Breaker: circuit.New(circuit.Config{}),
	})

	callTool(t, deps, "brand_research", map[string]any{"url": "https://acme.invalid", "depth": "full"})
	if searches.Load() == 0 {
		t.Error("brand_research sent no search to the operator's own engine")
	}
}

// namedProvider gives a test provider the name a router knows it by.
type namedProvider struct {
	search.Provider
	name string
}

func (p namedProvider) Name() string { return p.name }

func (p namedProvider) Endpoint() string {
	if hosted, ok := p.Provider.(interface{ Endpoint() string }); ok {
		return hosted.Endpoint()
	}
	return ""
}

type failingProvider struct{ mockProviderWithURL }

func (*failingProvider) Web(context.Context, search.WebSearchParams) ([]search.SearchResult, error) {
	return nil, errors.New("down")
}

// With SEARCH_ROUTING on, the tools hold a router. What counts is the provider
// that answered: the operator's own engine on a listed host opens its results,
// and a public provider the router fell back to does not.
func TestRoutedSearchOnAListedHost(t *testing.T) {
	deps, page, hits := listedWiki(t)
	internal := namedProvider{&onListedHost{mockProviderWithURL{url: page}, page}, "searxng"}
	public := namedProvider{&mockProviderWithURL{url: page}, "duckduckgo"}
	route := search.RouterConfig{Routing: search.RoutingConfig{Web: []string{"searxng", "duckduckgo"}}}

	deps.Search = search.NewRouter(map[string]search.Provider{"searxng": internal, "duckduckgo": public}, route)
	_, res := callTool(t, deps, "search_and_scrape", map[string]any{"query": "vaccine", "num_results": 1})
	if out, _ := json.Marshal(res); !strings.Contains(string(out), "INTERNAL-PLAN") {
		t.Errorf("the result of the operator's own engine was not read: %s", out)
	}
	hits()

	down := namedProvider{&failingProvider{}, "searxng"}
	deps.Search = search.NewRouter(map[string]search.Provider{"searxng": down, "duckduckgo": public}, route)
	_, res = callTool(t, deps, "search_and_scrape", map[string]any{"query": "vaccine fallback", "num_results": 1})
	if out, _ := json.Marshal(res); strings.Contains(string(out), "INTERNAL-PLAN") {
		t.Error("a public provider's result led into the internal site")
	}
	if got := hits(); len(got) != 0 {
		t.Errorf("a public provider's result reached the internal site: %v", got)
	}
}

// A call that names a listed site and a call that finds the same site by name
// do not share a cached answer.
func TestBrandLookupByNameDoesNotReuseANamedSitesAnswer(t *testing.T) {
	const site = "https://wiki.corp.invalid"
	if err := scraper.SetPrivateHosts([]string{"wiki.corp.invalid"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
	deps.Search = &mockProviderWithURL{url: site + "/"}
	deps.Cache = cache.NewMemory(cache.MemoryConfig{MaxSizeMB: 4})

	if _, res := callTool(t, deps, "brand_research", map[string]any{"url": site}); res.IsError {
		out, _ := json.Marshal(res)
		t.Fatalf("a listed site the caller names: %s", out)
	}
	// The answer carries the name it was asked with. One taken from the cache
	// of the first call would carry that call's name.
	_, res := callTool(t, deps, "brand_research", map[string]any{"company_name": "Acme Widgets"})
	if out, _ := json.Marshal(res); !strings.Contains(string(out), "Acme Widgets") {
		t.Errorf("the lookup by name returned the named call's answer: %s", out)
	}
}

// The site a brand lookup settles on is a shortened form of the caller's
// address. A listed name opens only for an address that is itself listed.
func TestBrandLookupNeedsTheCallersOwnAddressListed(t *testing.T) {
	if err := scraper.SetPrivateHosts([]string{"wiki.corp.invalid"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	for _, c := range []struct {
		caller        string
		listed, named bool
	}{
		{"https://wiki.corp.invalid/brand", true, true},
		{"wiki.corp.invalid", true, true},
		{"https://www.wiki.corp.invalid", true, false},
		{"https://evil.wiki.corp.invalid/", true, false},
		{"", true, false},
	} {
		if listed, named := listedBrandSite(c.caller, "wiki.corp.invalid"); listed != c.listed || named != c.named {
			t.Errorf("%q: listed=%v named=%v, want %v %v", c.caller, listed, named, c.listed, c.named)
		}
	}
	if listed, named := listedBrandSite("https://example.com", "example.com"); listed || named {
		t.Error("a public site counts as listed")
	}
}

// A listed site is not looked up at BrandFetch: its name stays inside.
func TestListedBrandSiteIsNotSentToBrandFetch(t *testing.T) {
	var asked atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer api.Close()
	defer swapBrandFetchAPIBaseURL(api.URL, api.Client())()
	if err := scraper.SetPrivateHosts([]string{"wiki.corp.invalid"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	deps := setupTestDeps()
	deps.BrandFetchAPIKey = "test-key"
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
	engine := &countedSearch{mockProviderWithURL: mockProviderWithURL{url: "https://example.com/"}}
	deps.Search = engine
	deps.Cache = cache.NewMemory(cache.MemoryConfig{MaxSizeMB: 4})

	// Neither is the search engine asked, which would get the site's name.
	callTool(t, deps, "brand_research", map[string]any{"url": "https://wiki.corp.invalid", "depth": "full"})
	if n, searched := asked.Load(), engine.asked.Load(); n != 0 || searched != 0 {
		t.Errorf("a listed site: BrandFetch got %d requests, the search engine %d", n, searched)
	}
	callTool(t, deps, "brand_research", map[string]any{"url": "https://acme.invalid", "depth": "full"})
	if asked.Load() == 0 || engine.asked.Load() == 0 {
		t.Errorf("a public site: BrandFetch got %d requests, the search engine %d", asked.Load(), engine.asked.Load())
	}
}

// A listed site is researched under the name the caller gave. The shortened
// form the tool uses for public sites would be another site.
func TestListedBrandSiteKeepsItsFullName(t *testing.T) {
	if err := scraper.SetPrivateHosts([]string{"brand.corp.invalid", "intranet"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	for caller, want := range map[string]string{
		"https://brand.corp.invalid/kit": "brand.corp.invalid", // listed: kept
		"http://intranet/":               "intranet",
		"https://brand.example.com/kit":  "example.com", // public: shortened as before
	} {
		domain, _, err := resolveBrandDomain(context.Background(), setupTestDeps(), caller, "")
		if err != nil || domain != want {
			t.Errorf("%s: domain %q, %v, want %q", caller, domain, err, want)
		}
	}
}

type countedSearch struct {
	mockProviderWithURL
	asked atomic.Int32
}

func (c *countedSearch) Web(ctx context.Context, p search.WebSearchParams) ([]search.SearchResult, error) {
	c.asked.Add(1)
	return c.mockProviderWithURL.Web(ctx, p)
}

// A name is looked up at outside services, so the host name of a listed site
// is not accepted as one.
func TestListedHostNameIsNotLookedUpAsACompanyName(t *testing.T) {
	if err := scraper.SetPrivateHosts([]string{"wiki.corp.invalid"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scraper.SetPrivateHosts(nil) })
	deps := setupTestDeps()
	engine := &countedSearch{mockProviderWithURL: mockProviderWithURL{url: "https://example.com/"}}
	deps.Search = engine
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{ChromePath: scraper.ChromeDisabled})
	deps.Cache = cache.NewMemory(cache.MemoryConfig{MaxSizeMB: 4})

	if err := scraper.SetPrivateHosts([]string{"wiki.corp.invalid", "intranet", "www.portal.invalid"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wiki.corp.invalid", "https://www.wiki.corp.invalid/brand", "intranet", "www.portal.invalid"} {
		_, res := callTool(t, deps, "brand_research", map[string]any{"company_name": name})
		if out, _ := json.Marshal(res); !res.IsError || !strings.Contains(string(out), "url") {
			t.Errorf("%s as a company name: %s", name, out)
		}
	}
	if n := engine.asked.Load(); n != 0 {
		t.Errorf("the search engine got %d queries with the listed name", n)
	}
	// Any other name is searched for as before.
	callTool(t, deps, "brand_research", map[string]any{"company_name": "Acme Widgets"})
	if engine.asked.Load() == 0 {
		t.Error("an ordinary company name was not searched for")
	}
}
