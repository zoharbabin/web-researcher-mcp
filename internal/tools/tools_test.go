package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/razvandimescu/gopdf/pdf"
	"golang.org/x/sync/singleflight"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/cache"
	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/consent"
	"github.com/zoharbabin/web-researcher-mcp/internal/content"
	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
	"github.com/zoharbabin/web-researcher-mcp/internal/memory"
	"github.com/zoharbabin/web-researcher-mcp/internal/metrics"
	"github.com/zoharbabin/web-researcher-mcp/internal/persist"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
	"github.com/zoharbabin/web-researcher-mcp/internal/session"
	"github.com/zoharbabin/web-researcher-mcp/internal/useranalytics"
	"github.com/zoharbabin/web-researcher-mcp/internal/workspace"
)

// TestMain redirects scraper.JinaReaderURL to a local stub for the whole test
// binary (#270): the Jina Reader scrape tier is unconditional (no API-key
// gate), so every test in this package that builds a scraper.Pipeline against
// a local httptest server would otherwise leak a real network call to
// r.jina.ai. The stub returns empty content, so it behaves like Jina having
// nothing to add — the remaining tiers decide the result exactly as they did
// before this tier existed.
// realArchiveGuard is the unstubbed scraper.GuardArchiveTarget, saved by TestMain.
var realArchiveGuard func(context.Context, string) error

func TestMain(m *testing.M) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"status":20000,"data":{"content":""}}`))
	}))
	scraper.JinaReaderURL = stub.URL + "/"
	// Link-verifier tests use loopback targets, which the real Internet Archive
	// guard refuses by design. archive_source_test.go re-enables it where tested.
	realArchiveGuard = scraper.GuardArchiveTarget
	scraper.GuardArchiveTarget = func(context.Context, string) error { return nil }
	stopDNS := installFakeDNS()
	code := m.Run()
	stopDNS()
	stub.Close()
	os.Exit(code)
}

type mockProvider struct{}

func (m *mockProvider) Web(_ context.Context, params search.WebSearchParams) ([]search.SearchResult, error) {
	return []search.SearchResult{
		{Title: "Test Result", URL: "https://example.com", Snippet: "A test snippet", PublishedAt: "2026-05-01T12:00:00Z"},
	}, nil
}

func (m *mockProvider) Images(_ context.Context, params search.ImageSearchParams) ([]search.ImageResult, error) {
	return []search.ImageResult{
		{Title: "Test Image", Link: "https://example.com/img.png", DisplayLink: "example.com"},
	}, nil
}

func (m *mockProvider) News(_ context.Context, params search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{
		{Title: "Test News", URL: "https://news.example.com/story", Source: "Example News", Snippet: "News snippet"},
	}, nil
}

func (m *mockProvider) Name() string { return "mock" }

// captureProvider records the WebSearchParams of the last Web call so a test can
// assert how the tool layer transformed the input (e.g. that a lens cleared the
// site filter and injected its domains into the query).
type captureProvider struct{ last search.WebSearchParams }

func (m *captureProvider) Web(_ context.Context, params search.WebSearchParams) ([]search.SearchResult, error) {
	m.last = params
	return []search.SearchResult{{Title: "Test Result", URL: "https://example.com", Snippet: "snip"}}, nil
}
func (m *captureProvider) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return nil, nil
}
func (m *captureProvider) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return nil, nil
}
func (m *captureProvider) Name() string { return "capture" }

// emptyWebProvider returns no web results, to exercise the search_and_scrape
// zero-results success branch.
type emptyWebProvider struct{}

func (m *emptyWebProvider) Web(_ context.Context, _ search.WebSearchParams) ([]search.SearchResult, error) {
	return []search.SearchResult{}, nil
}

func (m *emptyWebProvider) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return []search.ImageResult{}, nil
}

func (m *emptyWebProvider) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{}, nil
}

func (m *emptyWebProvider) Name() string { return "empty" }

type mockProviderWithURL struct {
	url string
}

func (m *mockProviderWithURL) Web(_ context.Context, params search.WebSearchParams) ([]search.SearchResult, error) {
	return []search.SearchResult{
		{Title: "Test Result", URL: m.url, Snippet: "A test snippet"},
	}, nil
}

func (m *mockProviderWithURL) Images(_ context.Context, params search.ImageSearchParams) ([]search.ImageResult, error) {
	return []search.ImageResult{}, nil
}

func (m *mockProviderWithURL) News(_ context.Context, params search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{}, nil
}

func (m *mockProviderWithURL) Name() string { return "mock-with-url" }

func newTestBreaker() *circuit.Breaker {
	return circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60})
}

// mockAcademicProvider implements AcademicProvider + CitationSearcher, so wiring
// it into AcademicProviders makes citation_graph register and exercises the
// academic_search academic path in tests.
type mockAcademicProvider struct{}

func (m *mockAcademicProvider) Name() string { return "openalex" }
func (m *mockAcademicProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock academic"}
}
func (m *mockAcademicProvider) Scholarly(_ context.Context, _ search.AcademicSearchParams) ([]search.AcademicResult, error) {
	return []search.AcademicResult{{Title: "Mock Paper", URL: "https://doi.org/10.1/x", DOI: "10.1/x", Year: 2024, Source: "openalex"}}, nil
}
func (m *mockAcademicProvider) Citations(_ context.Context, _ string, _ int) ([]search.AcademicResult, error) {
	return []search.AcademicResult{{Title: "Cites It", URL: "https://doi.org/10.2/y", DOI: "10.2/y", Year: 2025, Source: "openalex", IsInfluential: true}}, nil
}
func (m *mockAcademicProvider) References(_ context.Context, _ string, _ int) ([]search.AcademicResult, error) {
	return []search.AcademicResult{{Title: "Foundational", URL: "https://doi.org/10.0/z", DOI: "10.0/z", Year: 2017, Source: "openalex"}}, nil
}

// SupportsInfluenceSignal implements CitationSearcher, mirroring real OpenAlex
// (this mock is named "openalex"): counts-only edges, no influence signal
// (#655). The IsInfluential:true set on the Citations mock result above is
// deliberately unused signal noise a real OpenAlex response could carry
// (always false in production) — this method, not that field, is what gates
// citation_graph's influential_only filter.
func (m *mockAcademicProvider) SupportsInfluenceSignal() bool { return false }

// ResolveByDOI implements the DOIResolver capability: it returns the exact record
// ONLY for the DOI it knows (10.1234/x, a valid-shaped DOI the doiPattern accepts),
// and nil for anything else — modeling a real entity lookup that has no record for
// a fabricated/unknown DOI.
func (m *mockAcademicProvider) ResolveByDOI(_ context.Context, doi string) (*search.AcademicResult, error) {
	if doi == "10.1234/x" {
		return &search.AcademicResult{Title: "Mock Paper", URL: "https://doi.org/10.1234/x", DOI: "10.1234/x", Year: 2024, Source: "openalex"}, nil
	}
	return nil, nil
}

// mockFilingProvider implements FilingProvider, so wiring it makes filing_search
// register and exercises the EDGAR path in the drift tests.
type mockFilingProvider struct{}

func (m *mockFilingProvider) Name() string { return "edgar" }
func (m *mockFilingProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"US"}, RateClass: "free", Description: "mock edgar"}
}
func (m *mockFilingProvider) Filings(_ context.Context, _ search.FilingSearchParams) ([]search.FilingResult, error) {
	return []search.FilingResult{{Company: "Mock Corp", CIK: "0000320193", FormType: "10-K", FilingDate: "2024-01-01", Accession: "0000320193-24-000001", URL: "https://www.sec.gov/Archives/edgar/data/320193/x.htm", Source: "edgar"}}, nil
}

// mockCaseProvider implements CaseProvider for legal_search.
type mockCaseProvider struct{}

func (m *mockCaseProvider) Name() string { return "courtlistener" }
func (m *mockCaseProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"US"}, RateClass: "free", Description: "mock courtlistener"}
}
func (m *mockCaseProvider) Cases(_ context.Context, _ search.CaseSearchParams) ([]search.CaseResult, error) {
	return []search.CaseResult{{CaseName: "Mock v. Test", Citation: "1 U.S. 1", Court: "Supreme Court", CourtID: "scotus", DateFiled: "2024-01-01", CitationCount: 3, URL: "https://www.courtlistener.com/opinion/1/mock/", Source: "courtlistener"}}, nil
}

// mockEconProvider implements EconProvider for econ_search. calls (when set)
// counts every Econ invocation, and delay (when set) holds the call open so a
// singleflight coalescing test (#474) can reliably observe N concurrent
// callers landing in the same in-flight window.
type mockEconProvider struct {
	calls *atomic.Int64
	delay time.Duration
}

func (m *mockEconProvider) Name() string { return "fred" }
func (m *mockEconProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"US"}, RateClass: "free", Description: "mock fred"}
}
func (m *mockEconProvider) Econ(_ context.Context, _ search.EconSearchParams) ([]search.EconResult, error) {
	if m.calls != nil {
		m.calls.Add(1)
	}
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	return []search.EconResult{{SeriesID: "GDP", Title: "Gross Domestic Product", Units: "Billions", Frequency: "Quarterly", Source: "fred"}}, nil
}

// mockTrialProvider implements TrialProvider for clinical_search.
type mockTrialProvider struct{}

func (m *mockTrialProvider) Name() string { return "clinicaltrials" }
func (m *mockTrialProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock clinicaltrials"}
}
func (m *mockTrialProvider) Trials(_ context.Context, _ search.TrialSearchParams) ([]search.TrialResult, error) {
	return []search.TrialResult{{NCTID: "NCT00000000", Title: "Mock Trial", Status: "COMPLETED", Phases: []string{"PHASE1"}, Conditions: []string{"Covid19"}, Interventions: []string{"MockDrug"}, Sponsor: "Mock Sponsor", StartDate: "2024-01-01", HasResults: true, URL: "https://clinicaltrials.gov/study/NCT00000000", Source: "clinicaltrials"}}, nil
}

// mockAwesomeListProvider implements AwesomeListProvider for awesome_list_search.
type mockAwesomeListProvider struct{}

func (m *mockAwesomeListProvider) Name() string { return "ecosystems" }
func (m *mockAwesomeListProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock ecosystems"}
}
func (m *mockAwesomeListProvider) AwesomeLists(_ context.Context, params search.AwesomeListSearchParams) ([]search.AwesomeListResult, error) {
	if params.Topic == "nomatch" || params.Query == "nomatch" {
		return nil, nil
	}
	return []search.AwesomeListResult{{Name: "awesome-osint", FullName: "jivoi/awesome-osint", URL: "https://github.com/jivoi/awesome-osint", Description: "A curated list of amazingly awesome OSINT", ProjectsCount: 1431, Stars: 27176, Topics: []string{"osint", "awesome-list"}, LastSyncedAt: "2026-07-02T07:00:27.731Z", Source: "ecosystems"}}, nil
}

// mockMonarchProvider implements MonarchProvider for monarch_search.
type mockMonarchProvider struct{}

func (m *mockMonarchProvider) Name() string { return "monarch" }
func (m *mockMonarchProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock monarch"}
}
func (m *mockMonarchProvider) Search(_ context.Context, params search.MonarchSearchParams) ([]search.MonarchResult, error) {
	switch params.Operation {
	case "semsim":
		return []search.MonarchResult{{ID: "MONDO:0007947", Label: "Marfan syndrome", Score: 0.85, AncestorID: "HP:0001166", AncestorLabel: "Arachnodactyly", Source: "monarch"}}, nil
	case "entity":
		return []search.MonarchResult{{ID: "MONDO:0007947", Label: "Marfan syndrome", Category: "biolink:Disease", Description: "A connective tissue disorder.", CrossReferences: []string{"OMIM:154700"}, Source: "monarch"}}, nil
	case "associations":
		return []search.MonarchResult{{SubjectID: "HGNC:3603", SubjectLabel: "FBN1", ObjectID: "MONDO:0007947", ObjectLabel: "Marfan syndrome", Category: "biolink:CausalGeneToDiseaseAssociation", PrimaryKnowledgeSource: "infores:omim", Source: "monarch"}}, nil
	case "compare":
		return []search.MonarchResult{{Score: 0.72, AncestorID: "HP:0001166", AncestorLabel: "Arachnodactyly", Source: "monarch"}}, nil
	case "annotate":
		return []search.MonarchResult{{ID: "HP:0001166", Label: "Arachnodactyly", Text: "long fingers", Source: "monarch"}}, nil
	}
	return nil, nil
}

// mockContextSearcherProvider wraps mockProvider and additionally implements
// ContextSearcher so the search_and_scrape tool exercises the fast-path branch.
type mockContextSearcherProvider struct {
	mockProvider
	ctxResult *search.ContextResult
	ctxErr    error
}

func (m *mockContextSearcherProvider) Context(_ context.Context, _ search.ContextParams) (*search.ContextResult, error) {
	return m.ctxResult, m.ctxErr
}

// mockContextSearcherProviderWithURL extends mockProviderWithURL with a
// ContextSearcher implementation that always returns an error, exercising the
// fallback path in search_and_scrape.
type mockContextSearcherProviderWithURL struct {
	mockProviderWithURL
	ctxErr error
}

func (m *mockContextSearcherProviderWithURL) Context(_ context.Context, _ search.ContextParams) (*search.ContextResult, error) {
	return nil, m.ctxErr
}

// mockLocalProvider implements LocalProvider for local_search.
type mockLocalProvider struct{}

func (m *mockLocalProvider) Name() string { return "brave" }
func (m *mockLocalProvider) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "paid", Description: "mock brave local"}
}
func (m *mockLocalProvider) Local(_ context.Context, _ search.LocalSearchParams) ([]search.LocalResult, error) {
	return []search.LocalResult{{
		ID:          "local-mock-001",
		Name:        "Mock Coffee Shop",
		Address:     "123 Main St, Seattle, WA 98101",
		Lat:         47.6062,
		Lon:         -122.3321,
		Phone:       "+1-206-555-0100",
		Website:     "https://mockcoffee.example.com",
		Categories:  []string{"coffee shop", "cafe"},
		Rating:      4.5,
		RatingCount: 120,
		Hours:       []string{"Monday: 07:00-19:00"},
		Description: "A cozy mock coffee shop in downtown Seattle.",
		Source:      "brave",
	}}, nil
}

// mockModelProvider backs research_panel in tests — a fixed panel member that
// answers instantly without a real LLM credential. A non-nil err makes Ask
// fail instead, and calls (when set) counts every Ask invocation so a test
// can assert no extra call beyond the panel members themselves.
type mockModelProvider struct {
	name    string
	modelID string
	text    string
	err     error
	calls   *atomic.Int64
}

func (m *mockModelProvider) Name() string    { return m.name }
func (m *mockModelProvider) ModelID() string { return m.modelID }
func (m *mockModelProvider) Ask(_ context.Context, _ string) (ModelResponse, error) {
	if m.calls != nil {
		m.calls.Add(1)
	}
	if m.err != nil {
		return ModelResponse{}, m.err
	}
	return ModelResponse{Text: m.text, InputTokens: 10, OutputTokens: 20, LatencyMs: 5}, nil
}

// mockCTLogResolver and mockArchiveResolver back company_recon's two
// resolver-dependent phases in tests, mirroring the other mock*Provider types
// above — a minimal fixed result so the tool's fan-out and merge logic (not
// the live crt.sh/Wayback CDX APIs) is what's under test.
type mockCTLogResolver struct{}

func (m *mockCTLogResolver) Name() string { return "crt.sh" }
func (m *mockCTLogResolver) Lookup(_ context.Context, domain string, _ int) ([]search.CertEntry, error) {
	return []search.CertEntry{{Domain: "www." + domain, Issuer: "Mock CA", NotBefore: "2026-01-01", NotAfter: "2027-01-01", LoggedAt: "2026-01-01T00:00:00Z"}}, nil
}

type mockArchiveResolver struct{}

func (m *mockArchiveResolver) Name() string { return "wayback-cdx" }
func (m *mockArchiveResolver) Lookup(_ context.Context, domain string, _ int) ([]search.ArchiveEntry, error) {
	return []search.ArchiveEntry{{URL: "https://" + domain + "/api/status", Timestamp: "20260101000000", StatusCode: "200", MimeType: "application/json", Category: "api"}}, nil
}

func setupTestDeps() Dependencies {
	academic := &mockAcademicProvider{}
	filing := &mockFilingProvider{}
	caseProv := &mockCaseProvider{}
	econ := &mockEconProvider{}
	trial := &mockTrialProvider{}
	awesome := &mockAwesomeListProvider{}
	local := &mockLocalProvider{}
	monarch := &mockMonarchProvider{}
	return Dependencies{
		Cache:                cache.NewNoop(),
		Search:               &mockProvider{},
		AcademicProviders:    map[string]search.AcademicProvider{academic.Name(): academic},
		FilingProviders:      map[string]search.FilingProvider{filing.Name(): filing},
		CaseProviders:        map[string]search.CaseProvider{caseProv.Name(): caseProv},
		EconProviders:        map[string]search.EconProvider{econ.Name(): econ},
		TrialProviders:       map[string]search.TrialProvider{trial.Name(): trial},
		AwesomeListProviders: map[string]search.AwesomeListProvider{awesome.Name(): awesome},
		LocalProviders:       map[string]search.LocalProvider{local.Name(): local},
		MonarchProviders:     map[string]search.MonarchProvider{monarch.Name(): monarch},
		Scraper:              scraper.NewPipeline(scraper.PipelineConfig{MaxConcurrency: 2}),
		Content:              content.NewProcessor(),
		Sessions:             func() session.Manager { m, _ := session.NewManager(session.Config{MaxSessions: 100}); return m }(),
		Metrics:              metrics.NewCollector(),
		Auditor:              audit.NewNoop(),
		Logger:               slog.Default(),
		// Wire the full superset of optional regulated deps so every
		// conditionally-registered tool is visible to the CI drift tests
		// (TestToolsDocMatchesRegistry / TestAllToolsHaveAnnotations /
		// TestOutputSchemaMatchesResponse). Production gates these by feature flag.
		Consent:         consent.NewStoreManager(persist.NewMemoryStore()),
		UserAnalytics:   useranalytics.NewStoreRecorder(persist.NewMemoryStore()),
		Memory:          memory.NewStore(persist.NewMemoryStore(), 0),
		Workspaces:      workspace.NewStore(persist.NewMemoryStore(), 0),
		Monitor:         persist.NewMemoryStore(),
		CookieVault:     cookievault.NewPersistStore(persist.NewMemoryStore(), time.Hour),
		CookieCapturer:  cookievault.NewCapturer(&fakeLoginDriver{}, nil, 1, time.Minute),
		CTLogResolver:   &mockCTLogResolver{},
		ArchiveResolver: &mockArchiveResolver{},
		ResearchPanelProviders: []ModelProvider{
			&mockModelProvider{name: "mock-a", modelID: "model-a", text: "The sky is blue."},
			&mockModelProvider{name: "mock-b", modelID: "model-b", text: "The sky is blue."},
		},
		Singleflight: &singleflight.Group{},
	}
}

func createTestServer(deps Dependencies) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	RegisterAll(srv, deps)
	return srv
}

func connectTestClient(ctx context.Context, t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server connect failed: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect failed: %v", err)
	}
	return session
}

func TestRegisterAllDoesNotPanic(t *testing.T) {
	deps := setupTestDeps()
	createTestServer(deps)
}

func TestWebSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang testing"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	if output["query"] != "golang testing" {
		t.Fatalf("expected query 'golang testing', got %v", output["query"])
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

func TestWebSearchEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if text != "query is required" {
		t.Fatalf("expected 'query is required', got %q", text)
	}
}

// TestWebSearchLensOverridesSite guards the lens+site contract finding: the
// schema says a lens "overrides the site parameter", but the non-CX lens path
// left params.Site set, so a caller passing both got site AND the lens domains
// AND-ed together → an over-constrained empty result. A lens must clear site and
// scope via its own domains.
func TestWebSearchLensOverridesSite(t *testing.T) {
	ctx := context.Background()
	// The lens registry is an empty lazily-created singleton in tests; load the
	// embedded lenses so "security" resolves (same source the binary uses).
	if err := search.GetLensRegistry().LoadEmbedded(); err != nil {
		t.Fatalf("load embedded lenses: %v", err)
	}
	cap := &captureProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "ransomware", "lens": "security", "site": "example.com"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if cap.last.Site != "" {
		t.Errorf("lens must clear params.Site, got %q", cap.last.Site)
	}
	if !strings.Contains(cap.last.Query, "site:") {
		t.Errorf("lens should inject its domains into the query, got %q", cap.last.Query)
	}
	if strings.Contains(cap.last.Query, "example.com") {
		t.Errorf("the overridden site filter must not appear, got %q", cap.last.Query)
	}
}

// TestWebSearchSitesSingle verifies a single-domain sites param OR-joins into
// the same site: operator shape BuildSitesQuery produces (#374).
func TestWebSearchSitesSingle(t *testing.T) {
	ctx := context.Background()
	cap := &captureProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang", "sites": []string{"stackoverflow.com"}},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if len(cap.last.Sites) != 1 || cap.last.Sites[0] != "stackoverflow.com" {
		t.Errorf("expected Sites=[stackoverflow.com], got %v", cap.last.Sites)
	}
}

// TestWebSearchSitesMultipleORJoined verifies multiple domains land in
// WebSearchParams.Sites and buildQuery OR-joins them into the query text.
func TestWebSearchSitesMultipleORJoined(t *testing.T) {
	ctx := context.Background()
	cap := &captureProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang", "sites": []string{"stackoverflow.com", "github.com"}},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if len(cap.last.Sites) != 2 {
		t.Fatalf("expected 2 sites, got %v", cap.last.Sites)
	}
}

// TestWebSearchSiteAndSitesRejected guards the mutual-exclusivity contract:
// site and sites are alternative ways to scope a search, never both at once.
func TestWebSearchSiteAndSitesRejected(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang", "site": "example.com", "sites": []string{"github.com"}},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error when combining site and sites")
	}
}

// TestWebSearchSitesMalformedRejected guards ValidateSiteDomain enforcement:
// a scheme or whitespace in a sites entry would break the injected site:
// operator, so it must be rejected before reaching a provider.
func TestWebSearchSitesMalformedRejected(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang", "sites": []string{"https://example.com"}},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for a sites entry with a scheme")
	}
}

// TestWebSearchSitesCapEnforced guards MaxSiteDomains: more than the cap must
// be rejected outright rather than silently truncated, so a caller notices
// instead of getting a narrower search than they asked for.
func TestWebSearchSitesCapEnforced(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	tooMany := make([]string, search.MaxSiteDomains+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("example%d.com", i)
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "golang", "sites": tooMany},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error when sites exceeds MaxSiteDomains")
	}
}

// TestWebSearchLensOverridesSites mirrors TestWebSearchLensOverridesSite for
// the new sites param: a lens must clear Sites too, not just Site.
func TestWebSearchLensOverridesSites(t *testing.T) {
	ctx := context.Background()
	if err := search.GetLensRegistry().LoadEmbedded(); err != nil {
		t.Fatalf("load embedded lenses: %v", err)
	}
	cap := &captureProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "ransomware", "lens": "security", "sites": []string{"example.com"}},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	if len(cap.last.Sites) != 0 {
		t.Errorf("lens must clear params.Sites, got %v", cap.last.Sites)
	}
	if strings.Contains(cap.last.Query, "example.com") {
		t.Errorf("the overridden sites filter must not appear, got %q", cap.last.Query)
	}
}

func TestWebSearchLongQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	longQuery := strings.Repeat("x", 501)
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": longQuery},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for query exceeding 500 chars")
	}
}

func TestImageSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "image_search",
		Arguments: map[string]any{"query": "cats"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

func TestNewsSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": "technology"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

func TestAcademicSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "academic_search",
		Arguments: map[string]any{"query": "machine learning"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["query"] != "machine learning" {
		t.Fatalf("expected query 'machine learning', got %v", output["query"])
	}
}

func TestSequentialSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	// Step 1: Create session
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Initial search for topic X",
			"stepNumber":     float64(1),
			"nextStepNeeded": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	sessionID, ok := output["sessionId"].(string)
	if !ok || sessionID == "" {
		t.Fatal("expected sessionId in response")
	}

	// Step 2: Continue session
	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Found relevant paper on topic X",
			"stepNumber":     float64(2),
			"nextStepNeeded": false,
			"sessionId":      sessionID,
		},
	})
	if err != nil {
		t.Fatalf("CallTool step 2 failed: %v", err)
	}

	text = res.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse step 2 output: %v", err)
	}
	if output["isComplete"] != true {
		t.Fatal("expected isComplete=true on final step")
	}
}

// TestSequentialSearchMarkCompleteDecrementsActiveCount proves the #622 fix
// end-to-end: creating a session increments deps.Sessions.ActiveCount() (what
// stats://sessions' activeSessions passes through), and completing it via
// nextStepNeeded:false decrements it back — without deleting the session, so
// it stays readable via get_research_session.
func TestSequentialSearchMarkCompleteDecrementsActiveCount(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	before := deps.Sessions.ActiveCount()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Initial search for topic X",
			"stepNumber":     float64(1),
			"nextStepNeeded": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	sessionID := output["sessionId"].(string)

	if got := deps.Sessions.ActiveCount(); got != before+1 {
		t.Fatalf("ActiveCount after creating a session = %d, want %d", got, before+1)
	}

	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Found relevant paper on topic X",
			"stepNumber":     float64(2),
			"nextStepNeeded": false,
			"sessionId":      sessionID,
		},
	})
	if err != nil {
		t.Fatalf("CallTool step 2 failed: %v", err)
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse step 2 output: %v", err)
	}
	if output["isComplete"] != true {
		t.Fatal("expected isComplete=true on final step")
	}

	if got := deps.Sessions.ActiveCount(); got != before {
		t.Errorf("ActiveCount after completing the session = %d, want %d (back to baseline)", got, before)
	}

	if _, ok := deps.Sessions.GetIndex("default", "", sessionID); !ok {
		t.Error("completed session should still be readable via get_research_session's backing GetIndex")
	}
}

// TestSequentialSearchMissingSessionOnStep2 verifies that a step > 1 with no
// sessionId is rejected with guidance rather than silently forking a new,
// orphaned session (which would abandon the real research trail after a caller
// loses its sessionId mid-research).
func TestSequentialSearchMissingSessionOnStep2(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Step two with no session id",
			"stepNumber":     float64(2),
			"nextStepNeeded": true,
			// sessionId deliberately omitted
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected IsError=true for step 2 without a sessionId")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "missing sessionId") {
		t.Errorf("expected missing-sessionId guidance, got: %s", text)
	}
}

// TestSequentialSearchTotalStepsEstimatePersists verifies #525: an estimate set
// on step 1 is still reported on step 2, even though step 2's own request
// omits totalStepsEstimate entirely — previously the response echoed only the
// current call's input (always 0 on step 2+), silently dropping the estimate.
func TestSequentialSearchTotalStepsEstimatePersists(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":         "Initial search for topic X",
			"stepNumber":         float64(1),
			"nextStepNeeded":     true,
			"totalStepsEstimate": float64(5),
		},
	})
	if err != nil {
		t.Fatalf("CallTool step 1 failed: %v", err)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse step 1 output: %v", err)
	}
	sessionID, _ := output["sessionId"].(string)
	if sessionID == "" {
		t.Fatal("expected sessionId in step 1 response")
	}
	if got := output["totalStepsEstimate"]; got != float64(5) {
		t.Fatalf("step 1: totalStepsEstimate = %v, want 5", got)
	}

	res, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "Found relevant paper on topic X",
			"stepNumber":     float64(2),
			"nextStepNeeded": false,
			"sessionId":      sessionID,
			// totalStepsEstimate deliberately omitted — must still report 5.
		},
	})
	if err != nil {
		t.Fatalf("CallTool step 2 failed: %v", err)
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse step 2 output: %v", err)
	}
	if got := output["totalStepsEstimate"]; got != float64(5) {
		t.Errorf("step 2: totalStepsEstimate = %v, want 5 (must persist from step 1, #525)", got)
	}
}

func TestPatentSearchTool(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: "https://patents.google.com/patent/US20200012345A1/en"}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "patent_search",
		Arguments: map[string]any{
			"query":       "neural network acceleration",
			"search_type": "prior_art",
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	if output["query"] != "neural network acceleration" {
		t.Fatalf("expected query 'neural network acceleration', got %v", output["query"])
	}
	if output["searchType"] != "prior_art" {
		t.Fatalf("expected searchType 'prior_art', got %v", output["searchType"])
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

func TestPatentSearchEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "patent_search",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
}

func TestPatentSearchWithFilters(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: "https://patents.google.com/patent/US20200012345A1/en"}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "patent_search",
		Arguments: map[string]any{
			"query":         "machine learning",
			"assignee":      "Google Inc",
			"patent_office": "US",
			"year_from":     float64(2020),
			"year_to":       float64(2024),
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

func TestPatentSearchFilterRejectsNonMatching(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: "https://patents.google.com/patent/EP1234567B1/en"}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "patent_search",
		Arguments: map[string]any{
			"query":         "machine learning",
			"patent_office": "US",
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 0 {
		t.Fatalf("expected 0 results (EP patent filtered by US office), got %v", output["resultCount"])
	}
}

func TestPatentSearchFilterAllowsAll(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: "https://patents.google.com/patent/EP1234567B1/en"}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "patent_search",
		Arguments: map[string]any{
			"query":         "machine learning",
			"patent_office": "all",
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result with 'all' office, got %v", output["resultCount"])
	}
}

func TestPatentSearchFilterNoOffice(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: "https://patents.google.com/patent/WO2021123456A1/en"}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "patent_search",
		Arguments: map[string]any{
			"query": "machine learning",
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result with no office filter, got %v", output["resultCount"])
	}
}

func TestPatentSearchFilterMultipleOffices(t *testing.T) {
	offices := []struct {
		office string
		url    string
		expect float64
	}{
		{"US", "https://patents.google.com/patent/US10123456B2/en", 1},
		{"EP", "https://patents.google.com/patent/EP3456789A1/en", 1},
		{"WO", "https://patents.google.com/patent/WO2022000001A1/en", 1},
		{"JP", "https://patents.google.com/patent/JP6789012B2/en", 1},
		{"CN", "https://patents.google.com/patent/CN112345678A/en", 1},
		{"KR", "https://patents.google.com/patent/KR20200012345A/en", 1},
		{"US", "https://patents.google.com/patent/CN112345678A/en", 0},
		{"EP", "https://patents.google.com/patent/US10123456B2/en", 0},
	}

	for _, tt := range offices {
		t.Run(tt.office+"_"+tt.url, func(t *testing.T) {
			ctx := context.Background()
			deps := setupTestDeps()
			deps.Search = &mockProviderWithURL{url: tt.url}
			srv := createTestServer(deps)
			session := connectTestClient(ctx, t, srv)
			defer session.Close()

			res, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name: "patent_search",
				Arguments: map[string]any{
					"query":         "test",
					"patent_office": tt.office,
				},
			})
			if err != nil {
				t.Fatalf("CallTool failed: %v", err)
			}

			text := res.Content[0].(*mcp.TextContent).Text
			var output map[string]any
			if err := json.Unmarshal([]byte(text), &output); err != nil {
				t.Fatalf("failed to parse output: %v", err)
			}
			if output["resultCount"].(float64) != tt.expect {
				t.Fatalf("office=%s url=%s: expected %v results, got %v", tt.office, tt.url, tt.expect, output["resultCount"])
			}
		})
	}
}

func TestScrapePageTool(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html>
<html><head><title>Test Page</title><meta property="og:title" content="Test Title"/></head>
<body><article>
<h1>Main Heading</h1>
<p>This is test content from the httptest server. It contains enough text to be extracted properly by the scraping pipeline and should pass the minimum content length threshold of 100 characters for successful extraction.</p>
<p>Additional paragraph with more relevant information for the scraper to pick up during testing.</p>
</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ts.URL},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	if output["url"] != ts.URL {
		t.Fatalf("expected url %q, got %v", ts.URL, output["url"])
	}
	if output["contentType"] != "html" {
		t.Fatalf("expected contentType 'html', got %v", output["contentType"])
	}
	if output["trust"] != "untrusted-external-content" {
		t.Fatalf("expected trust boundary marker 'untrusted-external-content', got %v", output["trust"])
	}
	contentStr, _ := output["content"].(string)
	if !strings.Contains(contentStr, "Main Heading") {
		t.Fatal("expected content to contain 'Main Heading'")
	}
}

func TestScrapePageEmptyURL(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty url")
	}
}

func TestScrapePageHTTPError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ts.URL},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for HTTP 500")
	}
}

func TestScrapePageRawMode(t *testing.T) {
	const rawBody = `<html><head><title>Raw</title></head><body><script>alert('xss')</script><style>.x{}</style><p>visible</p></body></html>`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(rawBody))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ts.URL, "mode": "raw"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error result: %v", res.Content)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	// Raw mode must NOT sanitize: active <script>/<style> stay verbatim.
	contentStr, _ := output["content"].(string)
	if contentStr != rawBody {
		t.Fatalf("raw content should be byte-for-byte; got %q", contentStr)
	}
	if !strings.Contains(contentStr, "<script>") || !strings.Contains(contentStr, "<style>") {
		t.Fatal("raw mode must preserve <script>/<style> tags unsanitized")
	}
	// Real MIME from Content-Type header, not the normalized "html" classifier.
	if ct, _ := output["contentType"].(string); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected real MIME contentType, got %v", output["contentType"])
	}
	if raw, _ := output["raw"].(bool); !raw {
		t.Fatal("expected raw flag true")
	}
	// Even (especially) in raw mode, unsanitized bytes must carry the untrusted
	// boundary marker so the host treats them as data, not instructions.
	if output["trust"] != "untrusted-external-content" {
		t.Fatalf("raw mode must carry trust marker, got %v", output["trust"])
	}
}

func TestScrapePageRawVsFullDistinctCache(t *testing.T) {
	const body = `<!DOCTYPE html><html><head><title>Cache Test</title></head><body><article>
<h1>Heading</h1><p>This is the main article body with sufficient length to be extracted by the cleaning pipeline so that full mode returns sanitized readable text rather than the raw markup.</p>
<p>A second paragraph adds more extractable prose for the content processor.</p></article></body></html>`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(body))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	call := func(mode string) map[string]any {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "scrape_page",
			Arguments: map[string]any{"url": ts.URL, "mode": mode},
		})
		if err != nil {
			t.Fatalf("CallTool(%s) failed: %v", mode, err)
		}
		if res.IsError {
			t.Fatalf("CallTool(%s) error: %v", mode, res.Content)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("parse(%s): %v", mode, err)
		}
		return out
	}

	full := call("full")
	raw := call("raw")
	preview := call("preview")

	// All three modes must carry the untrusted-content boundary marker.
	for mode, out := range map[string]map[string]any{"full": full, "raw": raw, "preview": preview} {
		if out["trust"] != "untrusted-external-content" {
			t.Fatalf("mode %s missing trust marker, got %v", mode, out["trust"])
		}
	}

	// Distinct cache entries: full is sanitized (no <h1> markup), raw is verbatim.
	fullContent, _ := full["content"].(string)
	rawContent, _ := raw["content"].(string)
	if fullContent == rawContent {
		t.Fatal("raw and full must produce distinct content (separate cache keys)")
	}
	if strings.Contains(fullContent, "<h1>") {
		t.Fatal("full mode should be sanitized, not contain raw <h1> markup")
	}
	if !strings.Contains(rawContent, "<h1>") {
		t.Fatal("raw mode should contain verbatim <h1> markup")
	}
}

// TestScrapePageSparsityWarning (#358): a page whose extracted content clears
// the pipeline's >100-byte admission gate but stays under the 150-word
// sparsity floor must surface wordCount + sparsityWarning — the content-volume
// signal drives extractionQuality "thin" (#828) when no tier was exhausted and
// the page is just genuinely short.
func TestScrapePageSparsityWarning(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><html><head><title>Thin</title></head><body><article>
<p>This page contains only a brief summary of the topic, with no further detail currently available here at this time.</p>
</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ts.URL},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	wc, ok := output["wordCount"].(float64)
	if !ok || wc >= 150 {
		t.Fatalf("expected wordCount < 150, got %v", output["wordCount"])
	}
	warning, _ := output["sparsityWarning"].(string)
	if warning == "" {
		t.Fatal("expected non-empty sparsityWarning for thin content")
	}
	// A short page that no tier gave up on is "thin", not "complete" (#828).
	if quality, _ := output["extractionQuality"].(string); quality != "thin" {
		t.Fatalf("expected extractionQuality \"thin\" for a short page, got %v", output["extractionQuality"])
	}
}

func TestSearchAndScrapeTool(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html>
<html><head><title>Scraped Page</title></head>
<body><article>
<h1>Search Result Content</h1>
<p>This page was found by search and then scraped. It has enough content to pass the minimum threshold for content extraction and should be included in the combined output of search_and_scrape.</p>
<p>Second paragraph with additional detail about the topic being researched via the combined pipeline.</p>
</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: ts.URL}
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": "test topic"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	if output["query"] != "test topic" {
		t.Fatalf("expected query 'test topic', got %v", output["query"])
	}

	combined, _ := output["combinedContent"].(string)
	if combined == "" {
		t.Fatal("expected non-empty combinedContent")
	}
	if output["trust"] != "untrusted-external-content" {
		t.Fatalf("expected trust boundary marker on combinedContent, got %v", output["trust"])
	}
	if !strings.Contains(combined, "Search Result Content") {
		t.Fatal("expected combinedContent to include scraped content")
	}
	// Every source must also carry the per-source trust marker.
	sources, _ := output["sources"].([]any)
	if len(sources) == 0 {
		t.Fatal("expected at least one source")
	}
	for i, s := range sources {
		src, _ := s.(map[string]any)
		if src["trust"] != "untrusted-external-content" {
			t.Fatalf("source %d missing trust marker, got %v", i, src["trust"])
		}
	}
}

// TestSearchAndScrapeSparseSources (#358): every scraped source is a thin
// (< 150 word) paywall/bot-wall stub — each source must carry its own
// wordCount and the summary must count them via sparseSources.
func TestSearchAndScrapeSparseSources(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><html><head><title>Thin</title></head><body><article>
<p>This page contains only a brief summary of the topic, with no further detail currently available here at this time.</p>
</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: ts.URL}
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": "test topic"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	sources, _ := output["sources"].([]any)
	if len(sources) == 0 {
		t.Fatal("expected at least one source")
	}
	for i, s := range sources {
		src, _ := s.(map[string]any)
		wc, ok := src["wordCount"].(float64)
		if !ok || wc >= 150 {
			t.Fatalf("source %d expected wordCount < 150, got %v", i, src["wordCount"])
		}
	}
	summary := output["summary"].(map[string]any)
	sparse, ok := summary["sparseSources"].(float64)
	if !ok || sparse == 0 {
		t.Fatalf("expected summary.sparseSources > 0, got %v", summary["sparseSources"])
	}
}

// TestSearchAndScrapeSparseSourcesWithFilterByQuery guards against a
// regression where sparseSources was counted from the post-filter sources
// slice: thin content mechanically depresses scoreRelevance (little text to
// match query keywords against), so filter_by_query=true would silently drop
// the exact sources sparseSources exists to flag, reporting 0 even though
// every scraped source was a paywall stub.
func TestSearchAndScrapeSparseSourcesWithFilterByQuery(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><html><head><title>Thin</title></head><body><article>
<p>This page contains only a brief summary of the topic, with no further detail currently available here at this time.</p>
</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURL{url: ts.URL}
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "search_and_scrape",
		Arguments: map[string]any{
			"query":           "quantum computing breakthroughs",
			"filter_by_query": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	// filter_by_query is expected to strip the thin, off-topic source from
	// `sources` — but sparseSources must still reflect what was scraped.
	summary := output["summary"].(map[string]any)
	sparse, ok := summary["sparseSources"].(float64)
	if !ok || sparse == 0 {
		t.Fatalf("expected summary.sparseSources > 0 even with filter_by_query=true, got %v", summary["sparseSources"])
	}
}

// mockProviderWithURLs returns a fixed list of URLs as web search results —
// mockProviderWithURL only supports one, but filter_by_query behavior needs
// multiple sources with differing relevance to the query.
//
// It returns every URL whatever NumResults asks for, like providers that do
// not cap the count, and records the last NumResults it saw (#900).
type mockProviderWithURLs struct {
	urls       []string
	numResults atomic.Int32
}

// eiffelPageHTML and legoPageHTML are an on-topic and an off-topic page for
// the query "When was the Eiffel Tower completed". filter_by_query keeps the
// first and drops the second.
const eiffelPageHTML = `<!DOCTYPE html><html><head><title>Eiffel Tower</title></head><body><article>
<p>The Eiffel Tower is a wrought-iron lattice tower in Paris, France. Construction of the Eiffel Tower began in 1887 and the Eiffel Tower was completed in 1889, in time for the World's Fair. The Eiffel Tower remains one of the most visited monuments in the world.</p>
</article></body></html>`

const legoPageHTML = `<!DOCTYPE html><html><head><title>My LEGO Weekend</title></head><body><article>
<p>My seven year old spent the whole weekend building a LEGO model apartment for her school project. She picked out bright colors for the furniture and was very proud of the tiny kitchen she designed with her own bricks.</p>
</article></body></html>`

func (m *mockProviderWithURLs) Web(_ context.Context, params search.WebSearchParams) ([]search.SearchResult, error) {
	m.numResults.Store(int32(params.NumResults))
	results := make([]search.SearchResult, 0, len(m.urls))
	for i, u := range m.urls {
		results = append(results, search.SearchResult{Title: fmt.Sprintf("Result %d", i), URL: u, Snippet: "snippet"})
	}
	return results, nil
}

func (m *mockProviderWithURLs) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return []search.ImageResult{}, nil
}

func (m *mockProviderWithURLs) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{}, nil
}

func (m *mockProviderWithURLs) Name() string { return "mock-with-urls" }

// TestSearchAndScrapeFilterByQueryDefaultsTrueForClaim (#640): a claim call
// wants evidence about one specific statement, not general search breadth, so
// filter_by_query must default to true (dropping the off-topic source) when
// claim is set — even though it still defaults to false for a plain query.
func TestSearchAndScrapeFilterByQueryDefaultsTrueForClaim(t *testing.T) {
	onTopic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(eiffelPageHTML))
	}))
	defer onTopic.Close()

	offTopic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(legoPageHTML))
	}))
	defer offTopic.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mockProviderWithURLs{urls: []string{onTopic.URL, offTopic.URL}}
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	callAndCountSources := func(args map[string]any) int {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "search_and_scrape", Arguments: args})
		if err != nil {
			t.Fatalf("CallTool failed: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
		}
		var output map[string]any
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
			t.Fatalf("failed to parse output: %v", err)
		}
		sources, _ := output["sources"].([]any)
		return len(sources)
	}

	// claim set, filter_by_query omitted: defaults to true, off-topic source dropped.
	if n := callAndCountSources(map[string]any{
		"query": "When was the Eiffel Tower completed",
		"claim": "The Eiffel Tower was completed in 1889",
	}); n != 1 {
		t.Errorf("claim call with filter_by_query omitted: expected 1 source (off-topic filtered), got %d", n)
	}

	// claim set, filter_by_query explicitly false: default overridden, both sources kept.
	if n := callAndCountSources(map[string]any{
		"query":           "When was the Eiffel Tower completed",
		"claim":           "The Eiffel Tower was completed in 1889",
		"filter_by_query": false,
	}); n != 2 {
		t.Errorf("claim call with filter_by_query=false: expected 2 sources, got %d", n)
	}

	// no claim, filter_by_query omitted: still defaults to false (unchanged), both sources kept.
	if n := callAndCountSources(map[string]any{
		"query": "When was the Eiffel Tower completed",
	}); n != 2 {
		t.Errorf("plain query with filter_by_query omitted: expected 2 sources (default false unchanged), got %d", n)
	}
}

// TestSearchAndScrapeZeroResults exercises the len(searchResults)==0 success
// branch: it must still carry the contract fields (status, trust) and mirror
// the normal success shape (summary + sizeMetadata).
func TestSearchAndScrapeZeroResults(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &emptyWebProvider{}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": "nothing matches this"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error result: %v", res.Content)
	}

	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}

	if output["status"] != "complete" {
		t.Fatalf("zero-results status should be 'complete', got %v", output["status"])
	}
	if output["trust"] != "untrusted-external-content" {
		t.Fatalf("zero-results must carry trust marker, got %v", output["trust"])
	}
	if output["combinedContent"] != "" {
		t.Fatalf("zero-results combinedContent should be empty, got %v", output["combinedContent"])
	}
	summary, ok := output["summary"].(map[string]any)
	if !ok {
		t.Fatalf("zero-results must include summary block, got %v", output["summary"])
	}
	if summary["urlsReplaced"] != float64(0) {
		t.Errorf("zero-results urlsReplaced = %v, want 0 (#900)", summary["urlsReplaced"])
	}
	assertValidAgainstSchema(t, searchAndScrapeOutputSchema, output)
	if _, ok := output["sizeMetadata"].(map[string]any); !ok {
		t.Fatalf("zero-results must include sizeMetadata block, got %v", output["sizeMetadata"])
	}
	// #357: the zero-search-results path must also carry epistemic hints, same
	// as web_search/news_search/etc.
	hints, ok := output["hints"].(map[string]any)
	if !ok {
		t.Fatalf("expected hints object on zero results, got %v", output["hints"])
	}
	if hints["epistemicWarning"] != epistemicZeroResultWarning {
		t.Errorf("expected epistemicWarning %q, got %v", epistemicZeroResultWarning, hints["epistemicWarning"])
	}
}

func TestSearchAndScrapeEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
}

// TestSearchAndScrape_ContextFastPath verifies that when the resolved search
// provider implements ContextSearcher, search_and_scrape uses the server-side
// context assembly path and returns a properly shaped output with
// _contextSource, combinedContent, sources, and the trust marker.
func TestSearchAndScrape_ContextFastPath(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	provider := &mockContextSearcherProvider{
		ctxResult: &search.ContextResult{
			Context: "Paris is the capital of France.",
			Snippets: []search.ContextSnippet{
				{Title: "France Wiki", URL: "https://en.wikipedia.org/wiki/France", Text: "Paris is the capital of France.", Source: "brave"},
			},
			Source: "brave",
		},
	}

	deps := setupTestDeps()
	deps.Search = provider
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": "capital of France"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %v", res.Content)
	}

	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["status"] != "complete" {
		t.Fatalf("status = %v, want complete", output["status"])
	}
	if output["_contextSource"] != "brave" {
		t.Fatalf("_contextSource = %v, want brave", output["_contextSource"])
	}
	if output["trust"] != "untrusted-external-content" {
		t.Fatalf("trust = %v, want untrusted-external-content", output["trust"])
	}
	combined, _ := output["combinedContent"].(string)
	if combined == "" {
		t.Fatal("expected non-empty combinedContent from LLM context path")
	}
	if !strings.Contains(combined, "Paris") {
		t.Fatalf("combinedContent does not contain expected text: %q", combined)
	}
	sources, _ := output["sources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("expected 1 source, got %d", len(sources))
	}
}

// TestSearchAndScrape_ContextFastPath_FallsBackOnError verifies that when the
// ContextSearcher returns an error, search_and_scrape falls through to the
// normal search + scrape path (i.e. still returns a valid result).
func TestSearchAndScrape_ContextFastPath_FallsBackOnError(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><html><head><title>Fallback Page</title></head>` +
			`<body><article><h1>Fallback Content</h1>` +
			`<p>This content was fetched via the normal scrape path after the context endpoint failed.</p>` +
			`<p>It confirms the graceful fallback behaviour works correctly.</p>` +
			`</article></body></html>`))
	}))
	defer ts.Close()

	ctx := context.Background()
	providerWithURL := &mockContextSearcherProviderWithURL{
		mockProviderWithURL: mockProviderWithURL{url: ts.URL},
		ctxErr:              fmt.Errorf("403: plan does not include LLM context"),
	}

	deps := setupTestDeps()
	deps.Search = providerWithURL
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:  2,
		AllowPrivateIPs: true,
	})
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_and_scrape",
		Arguments: map[string]any{"query": "fallback test"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error (should have fallen back): %v", res.Content)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	// When the context fast-path falls back, _contextSource is NOT present.
	if _, has := output["_contextSource"]; has {
		t.Fatal("_contextSource should be absent on the fallback path")
	}
	combined, _ := output["combinedContent"].(string)
	if !strings.Contains(combined, "Fallback Content") {
		t.Fatalf("expected fallback scraped content, got: %q", combined)
	}
}

func TestWebSearchCaching(t *testing.T) {
	ctx := context.Background()
	metricsCollector := metrics.NewCollector()
	deps := Dependencies{
		Cache:    cache.NewMemory(cache.MemoryConfig{MaxSizeMB: 1}),
		Search:   &mockProvider{},
		Scraper:  scraper.NewPipeline(scraper.PipelineConfig{MaxConcurrency: 2}),
		Content:  content.NewProcessor(),
		Sessions: func() session.Manager { m, _ := session.NewManager(session.Config{MaxSessions: 100}); return m }(),
		Metrics:  metricsCollector,
		Auditor:  audit.NewNoop(),
		Logger:   slog.Default(),
	}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	// First call: should not be from cache
	_, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "cache test"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	stats := metricsCollector.GetToolStats()
	s := stats["web_search"]
	if s.CacheHits != 0 {
		t.Fatalf("expected 0 cache hits after first call, got %d", s.CacheHits)
	}

	// Second call with same query: should hit cache
	_, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "cache test"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	stats = metricsCollector.GetToolStats()
	s = stats["web_search"]
	if s.CacheHits != 1 {
		t.Fatalf("expected 1 cache hit after second call, got %d", s.CacheHits)
	}
}

// TestWebSearchSourceReputation guards #198: web_search results from known-tier
// hosts (e.g. sec.gov) must include a sourceReputation field; unknown hosts
// must omit it. The test uses enrichResultsWithReputation directly since it owns
// the output-shaping logic. The embedded reputation dataset is loaded at package
// init time so no explicit load is needed here.
func TestWebSearchSourceReputation(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{Title: "SEC filing", URL: "https://www.sec.gov/Archives/edgar/data/x.htm", Snippet: "annual report"},
		{Title: "Random blog", URL: "https://unknown-blog.example/post", Snippet: "just a post"},
	}

	enriched := enrichResultsWithReputation(results, "")
	if len(enriched) != 2 {
		t.Fatalf("want 2 results, got %d", len(enriched))
	}

	// sec.gov is tier:high in the dataset — must surface sourceReputation.
	if enriched[0]["sourceReputation"] == nil {
		t.Errorf("sec.gov result must have sourceReputation field")
	}
	// unknown-blog.example is not in the dataset — must omit the field.
	if enriched[1]["sourceReputation"] != nil {
		t.Errorf("unknown host must omit sourceReputation, got %v", enriched[1]["sourceReputation"])
	}
}

// TestWebSearchSourceReputationWithClaim guards that claim signal + reputation are
// both present in the same result when both apply.
func TestWebSearchSourceReputationWithClaim(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{
			Title:   "WHO report",
			URL:     "https://www.who.int/news/item/test",
			Snippet: "the pandemic caused significant mortality worldwide",
		},
	}
	enriched := enrichResultsWithReputation(results, "pandemic mortality")
	if len(enriched) != 1 {
		t.Fatalf("want 1 result")
	}
	if enriched[0]["sourceReputation"] == nil {
		t.Errorf("who.int must have sourceReputation")
	}
	if enriched[0]["claimSignal"] == nil {
		t.Errorf("claim signal should be present for matching snippet")
	}
}

// TestWebSearchClaimSignalUniform guards #235 item 2: when a claim is supplied,
// EVERY result carries a claimSignal key (the empty string when no snippet
// sentence is relevant), never a sometimes-absent field — so downstream
// null-checking sees a uniform shape.
func TestWebSearchClaimSignalUniform(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{Title: "Relevant", URL: "https://example.org/a", Snippet: "the pandemic caused significant mortality worldwide"},
		{Title: "Irrelevant", URL: "https://example.org/b", Snippet: "a recipe for chocolate chip cookies"},
	}
	enriched := enrichResultsWithReputation(results, "pandemic mortality")
	if len(enriched) != 2 {
		t.Fatalf("want 2 results, got %d", len(enriched))
	}
	for i, e := range enriched {
		if _, ok := e["claimSignal"]; !ok {
			t.Errorf("result %d: claimSignal key must be present when a claim is supplied", i)
		}
	}
	// The non-matching result must carry an empty signal, not be missing the key.
	if got := enriched[1]["claimSignal"]; got != "" {
		t.Errorf("non-matching result claimSignal = %q, want empty string", got)
	}
}

// TestWebSearchClaimSignalFromTitle (#633): a snippet that's too short to
// literally contain the claim's distinguishing terms must not doom claimSignal
// to empty when the result's title carries them instead — e.g. a headline
// like "COVID-19 Vaccines Not Linked to Miscarriage" states the claim outright
// while a truncated snippet below it might not repeat those exact words.
func TestWebSearchClaimSignalFromTitle(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{
			Title:   "COVID-19 Vaccines Not Linked to Miscarriage - Yale School of Medicine",
			URL:     "https://example.org/a",
			Snippet: "Read the latest health news and research updates from our team.",
		},
	}
	enriched := enrichResultsWithReputation(results, "COVID-19 vaccines cause miscarriage")
	if len(enriched) != 1 {
		t.Fatalf("want 1 result, got %d", len(enriched))
	}
	got, _ := enriched[0]["claimSignal"].(string)
	if got == "" {
		t.Errorf("claimSignal is empty, want a match drawn from the title since the snippet has no overlapping terms")
	}
}

// TestWebSearchClaimSignalFromExtraSnippets (#633): Brave's extraSnippets can
// carry claim-relevant text that the primary snippet omits; claimSignal must
// consider them too rather than only r.Snippet.
func TestWebSearchClaimSignalFromExtraSnippets(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{
			Title:         "Health News",
			URL:           "https://example.org/a",
			Snippet:       "Read the latest updates from our team.",
			ExtraSnippets: []string{"Vaccine safety data shows no link between mRNA vaccines and infertility."},
		},
	}
	enriched := enrichResultsWithReputation(results, "mRNA vaccines and infertility")
	if len(enriched) != 1 {
		t.Fatalf("want 1 result, got %d", len(enriched))
	}
	got, _ := enriched[0]["claimSignal"].(string)
	if got == "" {
		t.Errorf("claimSignal is empty, want a match drawn from extraSnippets since title/snippet have no overlapping terms")
	}
}

// TestWebSearchEnrichPreservesPublishedAt (#356): enrichResultsWithReputation
// rebuilds every web_search result as a fresh map — it must carry PublishedAt
// through rather than silently dropping it, and must omit the key entirely
// when the provider left it empty (never emit an empty publishedAt string).
func TestWebSearchEnrichPreservesPublishedAt(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{Title: "Dated", URL: "https://example.org/a", Snippet: "has a date", PublishedAt: "2026-05-01T12:00:00Z"},
		{Title: "Undated", URL: "https://example.org/b", Snippet: "no date"},
	}
	enriched := enrichResultsWithReputation(results, "")
	if len(enriched) != 2 {
		t.Fatalf("want 2 results, got %d", len(enriched))
	}
	if enriched[0]["publishedAt"] != "2026-05-01T12:00:00Z" {
		t.Errorf("publishedAt = %v, want 2026-05-01T12:00:00Z", enriched[0]["publishedAt"])
	}
	if _, ok := enriched[1]["publishedAt"]; ok {
		t.Errorf("publishedAt key must be omitted when the provider left it empty, got %v", enriched[1]["publishedAt"])
	}
}

// TestWebSearchEnrichPreservesEngagement (#281): enrichResultsWithReputation
// must carry a provider-supplied Engagement through to the "engagement" key,
// and must omit the key entirely when the provider left it nil (never emit a
// zero-valued engagement object).
func TestWebSearchEnrichPreservesEngagement(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{Title: "Engaged", URL: "https://example.org/a", Snippet: "has engagement", Engagement: &search.EngagementSignals{Points: 42, CommentCount: 7}},
		{Title: "Unengaged", URL: "https://example.org/b", Snippet: "no engagement"},
	}
	enriched := enrichResultsWithReputation(results, "")
	if len(enriched) != 2 {
		t.Fatalf("want 2 results, got %d", len(enriched))
	}
	eng, ok := enriched[0]["engagement"].(*search.EngagementSignals)
	if !ok || eng.Points != 42 || eng.CommentCount != 7 {
		t.Errorf("engagement = %v, want &EngagementSignals{Points:42, CommentCount:7}", enriched[0]["engagement"])
	}
	if _, ok := enriched[1]["engagement"]; ok {
		t.Errorf("engagement key must be omitted when the provider left it nil, got %v", enriched[1]["engagement"])
	}
}

// TestWebSearchEnrichPreservesExtraSnippets: enrichResultsWithReputation must
// carry a provider-supplied ExtraSnippets through to the "extraSnippets" key
// (Brave, with BRAVE_EXTRA_SNIPPETS=true), and must omit the key entirely
// when the provider left it empty (never emit an empty array).
func TestWebSearchEnrichPreservesExtraSnippets(t *testing.T) {
	t.Parallel()
	results := []search.SearchResult{
		{Title: "Extra", URL: "https://example.org/a", Snippet: "has extras", ExtraSnippets: []string{"one", "two"}},
		{Title: "Plain", URL: "https://example.org/b", Snippet: "no extras"},
	}
	enriched := enrichResultsWithReputation(results, "")
	if len(enriched) != 2 {
		t.Fatalf("want 2 results, got %d", len(enriched))
	}
	extra, ok := enriched[0]["extraSnippets"].([]string)
	if !ok || len(extra) != 2 || extra[0] != "one" || extra[1] != "two" {
		t.Errorf("extraSnippets = %v, want [one two]", enriched[0]["extraSnippets"])
	}
	if _, ok := enriched[1]["extraSnippets"]; ok {
		t.Errorf("extraSnippets key must be omitted when the provider left it empty, got %v", enriched[1]["extraSnippets"])
	}
}

func TestImageSearchEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "image_search",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
}

func TestNewsSearchEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
}

func TestAcademicSearchEmptyQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "academic_search",
		Arguments: map[string]any{"query": ""},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty query")
	}
}

// TestSearchToolsRejectWhitespaceQuery is the regression guard for the
// whitespace-trim consistency gap found in the v1.27.1 live-test pass: a
// whitespace-only query (e.g. "   ") must be trimmed and rejected as "query is
// required" — identical to an empty string — across every search tool, so it can
// never reach a provider and bill a junk search. (answer/structured_search
// already trimmed; web/news/image/academic/search_and_scrape/legal did not.)
func TestSearchToolsRejectWhitespaceQuery(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	for _, tool := range []string{"web_search", "news_search", "image_search", "academic_search", "search_and_scrape", "legal_search"} {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      tool,
			Arguments: map[string]any{"query": "   "},
		})
		if err != nil {
			t.Fatalf("%s CallTool failed: %v", tool, err)
		}
		if !res.IsError {
			t.Errorf("%s: whitespace-only query should be rejected, got success", tool)
		}
	}
}

// TestMemorySaveRejectsWhitespaceNote: a whitespace-only note must be rejected
// the same as an empty one, so a blank memory can't be persisted to the
// per-user store and then pollute recall.
func TestMemorySaveRejectsWhitespaceNote(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "memory_save",
		Arguments: map[string]any{"note": "   "},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Error("whitespace-only note should be rejected")
	}
}

func TestSequentialSearchEmptyStep(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sequential_search",
		Arguments: map[string]any{
			"searchStep":     "",
			"stepNumber":     float64(1),
			"nextStepNeeded": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected error for empty searchStep")
	}
}

func TestToolError(t *testing.T) {
	result := toolError("something went wrong")
	if !result.IsError {
		t.Fatal("expected IsError=true")
	}
	if len(result.Content) != 1 {
		t.Fatalf("expected 1 content item, got %d", len(result.Content))
	}
	tc, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatal("expected *TextContent")
	}
	if tc.Text != "something went wrong" {
		t.Fatalf("expected error text, got %q", tc.Text)
	}
}

// capturingAuditor records every logged event and reports a configurable
// IncludeRequestBody value, for asserting the query-gating + request-id wiring.
type capturingAuditor struct {
	mu             sync.Mutex
	events         []audit.AuditEvent
	includeReqBody bool
}

func (c *capturingAuditor) Log(ev audit.AuditEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}
func (c *capturingAuditor) IncludeRequestBody() bool { return c.includeReqBody }
func (c *capturingAuditor) Close()                   {}
func (c *capturingAuditor) last() audit.AuditEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.events[len(c.events)-1]
}

// TestAuditQueryNeverStoresRawQuery is the #486 regression guard: the literal
// query text must never reach audit metadata under either IncludeRequestBody
// setting, since audit logs are not registered with the datasubject registry
// (#85) and therefore have no GDPR erasure path for it.
func TestAuditQueryNeverStoresRawQuery(t *testing.T) {
	t.Parallel()
	for _, includeReqBody := range []bool{false, true} {
		cap := &capturingAuditor{includeReqBody: includeReqBody}
		deps := setupTestDeps()
		deps.Auditor = cap

		auditToolCallQuery(context.Background(), deps, "web_search", time.Millisecond, nil, "", "secret research topic", nil)

		ev := cap.last()
		if q, ok := ev.Metadata["query"]; ok {
			t.Errorf("includeReqBody=%v: raw query must NEVER be present, got %q", includeReqBody, q)
		}
		ql, ok := ev.Metadata["query_length"]
		if !ok {
			t.Fatalf("includeReqBody=%v: expected query_length in metadata", includeReqBody)
		}
		if ql.(int) != len("secret research topic") {
			t.Errorf("includeReqBody=%v: query_length = %v, want %d", includeReqBody, ql, len("secret research topic"))
		}
	}
}

func TestAuditQueryGatingOmitsHash(t *testing.T) {
	t.Parallel()
	cap := &capturingAuditor{includeReqBody: false}
	deps := setupTestDeps()
	deps.Auditor = cap

	auditToolCallQuery(context.Background(), deps, "web_search", time.Millisecond, nil, "", "secret research topic", nil)

	ev := cap.last()
	if _, ok := ev.Metadata["query_hash"]; ok {
		t.Error("query_hash must not be set when IncludeRequestBody=false")
	}
}

func TestAuditQueryGatingIncludesHash(t *testing.T) {
	t.Parallel()
	cap := &capturingAuditor{includeReqBody: true}
	deps := setupTestDeps()
	deps.Auditor = cap

	const query = "open research topic"
	auditToolCallQuery(context.Background(), deps, "web_search", time.Millisecond, nil, "", query, nil)

	ev := cap.last()
	h, ok := ev.Metadata["query_hash"]
	if !ok {
		t.Fatal("expected query_hash in metadata when IncludeRequestBody=true")
	}
	want := sha256.Sum256([]byte(query))
	if h.(string) != hex.EncodeToString(want[:]) {
		t.Errorf("query_hash = %v, want sha256(%q)", h, query)
	}
	if ql, ok := ev.Metadata["query_length"]; !ok || ql.(int) != len(query) {
		t.Errorf("expected query_length=%d alongside query_hash, got %v", len(query), ev.Metadata["query_length"])
	}
}

func TestAuditMasksErrorMessage(t *testing.T) {
	t.Parallel()
	cap := &capturingAuditor{includeReqBody: true}
	deps := setupTestDeps()
	deps.Auditor = cap

	// Synthetic key-shaped values assembled at runtime so no contiguous
	// credential literal lands in source (keeps secret scanners quiet); the
	// token= query-param rule still fires on the joined string.
	tokenVal := "val-" + "0123456789abcdef"
	err := errorString("provider failed: token=" + tokenVal)
	auditToolCallQuery(context.Background(), deps, "web_search", time.Millisecond, err, "upstream_error", "some query", nil)

	ev := cap.last()
	if _, ok := ev.Metadata["query"]; ok {
		t.Error("raw query must never be present in metadata")
	}
	if e := ev.Metadata["error"].(string); strings.Contains(e, tokenVal) {
		t.Errorf("error metadata leaked a secret: %q", e)
	}
}

func TestAuditSetsRequestIDFromContext(t *testing.T) {
	t.Parallel()
	cap := &capturingAuditor{}
	deps := setupTestDeps()
	deps.Auditor = cap

	ctx := context.WithValue(context.Background(), auth.ContextKeyRequestID, "req-correlate-123")
	auditToolCall(ctx, deps, "scrape_page", time.Millisecond, nil, "")

	if got := cap.last().RequestID; got != "req-correlate-123" {
		t.Errorf("RequestID = %q, want correlated value from context", got)
	}
}

func TestAuditToolCallNoQueryHasNoQueryMeta(t *testing.T) {
	t.Parallel()
	cap := &capturingAuditor{includeReqBody: false}
	deps := setupTestDeps()
	deps.Auditor = cap

	auditToolCall(context.Background(), deps, "image_search", time.Millisecond, nil, "")

	ev := cap.last()
	if _, ok := ev.Metadata["query"]; ok {
		t.Error("no query metadata expected for query-less call")
	}
	if _, ok := ev.Metadata["query_length"]; ok {
		t.Error("no query_length metadata expected for query-less call")
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

func TestToolsWorkWithRouter(t *testing.T) {
	// Verify that tools work correctly when the Provider is a Router
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"organic_results": []map[string]any{
				{"position": 1, "title": "Router Result", "link": "https://router.example.com", "snippet": "Via router", "displayed_link": "router.example.com"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	cfg := config.SearchConfig{
		SearchAPIKey: "test-key",
	}
	searchDeps := search.Deps{
		HTTPClient: ts.Client(),
		Breaker:    nil, // AvailableProviders creates its own breakers via the router
	}

	// Manually create a searchapi provider pointed at our test server
	provider := search.NewSearchAPIProvider(cfg.SearchAPIKey, search.Deps{
		HTTPClient: ts.Client(),
		Breaker:    newTestBreaker(),
	})
	provider.SetBaseURL(ts.URL)
	_ = searchDeps // used only for the pattern illustration

	providers := map[string]search.Provider{
		"searchapi": provider,
	}
	router := search.NewRouter(providers, search.RouterConfig{
		Routing: search.RoutingConfig{Default: []string{"searchapi"}},
	})

	deps := Dependencies{
		Cache:    cache.NewNoop(),
		Search:   router,
		Scraper:  scraper.NewPipeline(scraper.PipelineConfig{MaxConcurrency: 2}),
		Content:  content.NewProcessor(),
		Sessions: func() session.Manager { m, _ := session.NewManager(session.Config{MaxSessions: 100}); return m }(),
		Metrics:  metrics.NewCollector(),
		Auditor:  audit.NewNoop(),
		Logger:   slog.Default(),
	}

	ctx := context.Background()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "test via router"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output map[string]any
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["resultCount"].(float64) != 1 {
		t.Fatalf("expected 1 result, got %v", output["resultCount"])
	}
}

// TestRegulatedToolDenialsAreAuditedAndMetered verifies metrics+audit PARITY on
// the regulated tools' refusal paths: an unauthenticated (anonymous/STDIO)
// caller is denied, and each denial emits exactly one audit event (Success=false,
// errCode=unauthenticated, no tool input) AND increments the per-tool metric.
func TestRegulatedToolDenialsAreAuditedAndMetered(t *testing.T) {
	for _, tool := range []string{"memory_save", "memory_recall", "workspace_contribute", "workspace_read", "get_my_analytics"} {
		t.Run(tool, func(t *testing.T) {
			cap := &capturingAuditor{}
			mc := metrics.NewCollector()
			deps := setupTestDeps()
			deps.Auditor = cap
			deps.Metrics = mc

			ctx := context.Background()
			srv := createTestServer(deps)
			sess := connectTestClient(ctx, t, srv)
			defer sess.Close()

			args := map[string]any{}
			switch tool {
			case "memory_save":
				args["note"] = "x"
			case "workspace_contribute":
				args["workspace_id"] = "w1"
				args["note"] = "x"
			case "workspace_read":
				args["workspace_id"] = "w1"
			}
			if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args}); err != nil {
				t.Fatalf("CallTool(%s) failed: %v", tool, err)
			}

			// Exactly one audit event for this denied call, Success=false, no PII.
			evs := cap.events
			if len(evs) != 1 {
				t.Fatalf("%s: expected 1 audit event on denial, got %d", tool, len(evs))
			}
			ev := evs[0]
			if ev.Success {
				t.Errorf("%s: denial event must have Success=false", tool)
			}
			if ev.ErrorCode != "unauthenticated" {
				t.Errorf("%s: errCode = %q, want unauthenticated", tool, ev.ErrorCode)
			}
			if ev.ToolName != tool {
				t.Errorf("%s: tool name = %q", tool, ev.ToolName)
			}
			// Metric parity: the denied call is counted for this tool.
			if got := mc.GetToolStats()[tool].TotalCalls; got != 1 {
				t.Errorf("%s: metric TotalCalls = %d, want 1", tool, got)
			}
		})
	}
}

// numCapturingProvider records the NumResults it was asked for, to assert the
// tool-boundary clamp.
type numCapturingProvider struct {
	mu   sync.Mutex
	seen int
}

func (p *numCapturingProvider) Web(_ context.Context, params search.WebSearchParams) ([]search.SearchResult, error) {
	p.mu.Lock()
	p.seen = params.NumResults
	p.mu.Unlock()
	return []search.SearchResult{{Title: "t", URL: "https://e.com", Snippet: "s"}}, nil
}
func (p *numCapturingProvider) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return nil, nil
}
func (p *numCapturingProvider) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return nil, nil
}
func (p *numCapturingProvider) Name() string { return "numcap" }

// TestNumResultsClampedAtBoundary verifies web_search clamps an over-limit
// num_results to the documented ceiling before it reaches the provider (ASI06
// fan-out / billing bound, defense-in-depth), AND (#624) that the response
// body surfaces the original request via requestedNumResults so a caller
// relying on a specific count sees the gap instead of silently
// under-receiving.
func TestNumResultsClampedAtBoundary(t *testing.T) {
	cap := &numCapturingProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	ctx := context.Background()
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "x", "num_results": 50},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	cap.mu.Lock()
	got := cap.seen
	cap.mu.Unlock()
	if got != maxNumResults {
		t.Errorf("num_results=50 should clamp to %d at the boundary, provider saw %d", maxNumResults, got)
	}

	var body map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if got, want := body["requestedNumResults"], float64(50); got != want {
		t.Errorf("requestedNumResults = %v, want %v", got, want)
	}
	if rc, ok := body["resultCount"].(float64); !ok || rc > float64(maxNumResults) {
		t.Errorf("resultCount = %v, want <= %d", body["resultCount"], maxNumResults)
	}
}

// TestNumResultsClampedAtBoundary_CacheHit verifies the requestedNumResults
// signal (#624) is applied on a cache-hit response too, keyed to the CALLING
// request rather than baked into the cached blob — two different callers
// hitting the same cache entry with different over-limit requests must each
// see their own requested value, not whichever value first populated the
// cache.
func TestNumResultsClampedAtBoundary_CacheHit(t *testing.T) {
	cap := &numCapturingProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	ctx := context.Background()
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	// First call populates the cache (also over-limit, at a different value).
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "cache-hit-test", "num_results": 50},
	}); err != nil {
		t.Fatalf("CallTool (populate): %v", err)
	}

	// Second call: same query (post-clamp num_results is identical, so this
	// hits the same cache key), but a different over-limit request.
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "cache-hit-test", "num_results": 99999},
	})
	if err != nil {
		t.Fatalf("CallTool (cache hit): %v", err)
	}

	var body map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if got, want := body["requestedNumResults"], float64(99999); got != want {
		t.Errorf("requestedNumResults = %v, want %v (this call's own request, not the cache-populating call's)", got, want)
	}
}

// TestNumResultsWithinBounds_NoRequestedField verifies requestedNumResults
// (#624) is absent entirely when num_results is within the documented ceiling
// — the field signals a clamp, so it must not appear on ordinary requests.
func TestNumResultsWithinBounds_NoRequestedField(t *testing.T) {
	cap := &numCapturingProvider{}
	deps := setupTestDeps()
	deps.Search = cap
	ctx := context.Background()
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "web_search",
		Arguments: map[string]any{"query": "y", "num_results": 5},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	var body map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if _, present := body["requestedNumResults"]; present {
		t.Errorf("requestedNumResults must be absent for an in-bounds request, got %v", body["requestedNumResults"])
	}
}

func TestGetMyAnalyticsResponse(t *testing.T) {
	t.Parallel()

	deps := setupTestDeps()
	ctx := context.Background()
	srv := createTestServer(deps)
	sess := connectTestClient(ctx, t, srv)
	defer sess.Close()

	// Unauthenticated user (anonymous by default in test)
	result, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_my_analytics",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if result == nil {
		t.Fatal("result is nil")
	}
	if len(result.Content) == 0 {
		t.Fatal("no content in result")
	}

	textContent, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content type: %T", result.Content[0])
	}

	// Parse JSON response
	var response map[string]interface{}
	if err := json.Unmarshal([]byte(textContent.Text), &response); err != nil {
		t.Fatalf("failed to parse response JSON: %v\nResponse: %s", err, textContent.Text)
	}

	// Verify response structure
	status, ok := response["status"].(string)
	if !ok {
		t.Fatal("missing or invalid 'status' field in response")
	}

	// Unauthenticated users should get "unavailable"
	if status != "unavailable" {
		t.Errorf("expected status=unavailable, got %s; full response: %v", status, response)
	}

	// Should have a reason field
	if reason, ok := response["reason"].(string); !ok || reason == "" {
		t.Error("missing reason field in response")
	}

	// Verify the response text contains no errors
	if result.IsError {
		t.Error("result should not be marked as error")
	}
}

// TestExtractionQualityLabel (#828): precedence is empty, partial, thin, complete.
func TestExtractionQualityLabel(t *testing.T) {
	t.Parallel()
	const warn = "thin"
	tests := []struct {
		name    string
		words   int
		partial bool
		warning string
		want    string
	}{
		{"zero words", 0, false, warn, "empty"},
		{"zero words beats partial", 0, true, warn, "empty"},
		{"zero words without warning", 0, false, "", "empty"},
		{"partial beats thin", 10, true, warn, "partial"},
		{"partial with enough words", 500, true, "", "partial"},
		{"thin", 10, false, warn, "thin"},
		{"complete", 500, false, "", "complete"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := extractionQualityLabel(tt.words, tt.partial, tt.warning); got != tt.want {
				t.Errorf("extractionQualityLabel(%d, %v, %q) = %q, want %q", tt.words, tt.partial, tt.warning, got, tt.want)
			}
		})
	}
}

// TestScrapePageScannedPDF (#828): a PDF with pages and no text layer returns
// extractionQuality "empty" and a warning that names the scanned PDF.
func TestScrapePageScannedPDF(t *testing.T) {
	c := pdf.NewCreator()
	c.NewPage(612, 792)
	c.NewPage(612, 792)
	data, err := c.Build()
	if err != nil {
		t.Fatalf("building fixture PDF: %v", err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(data)
	}))
	defer ts.Close()

	ctx := context.Background()
	deps := setupTestDeps()
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{MaxConcurrency: 2, AllowPrivateIPs: true})
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scrape_page",
		Arguments: map[string]any{"url": ts.URL + "/scan.pdf"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output["extractionQuality"] != "empty" {
		t.Errorf("extractionQuality = %v, want empty", output["extractionQuality"])
	}
	if wc, _ := output["wordCount"].(float64); wc != 0 {
		t.Errorf("wordCount = %v, want 0", output["wordCount"])
	}
	want := "PDF has 2 pages but no text layer (scanned images). OCR is not supported."
	if output["sparsityWarning"] != want {
		t.Errorf("sparsityWarning = %v, want %q", output["sparsityWarning"], want)
	}
}
