package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// mockOAResolver is a fixed-response search.OAResolver stub for #533 tests —
// it never hits the network, mirroring the other mock*Resolver types in
// tools_test.go.
type mockOAResolver struct {
	oa     bool
	pdfURL string
	found  bool
	err    error
}

func (m *mockOAResolver) Name() string { return "mock-unpaywall" }
func (m *mockOAResolver) Resolve(_ context.Context, _ string) (bool, string, bool, error) {
	return m.oa, m.pdfURL, m.found, m.err
}

// failingPaperFetcher implements search.AcademicProvider + search.PaperFetcher,
// with FetchPaper always returning a non-nil, non-not-found error — modeling a
// genuine upstream failure (rate limit, network, 5xx) as opposed to "no record".
type failingPaperFetcher struct {
	err error
}

func (f *failingPaperFetcher) Name() string { return "semanticscholar" }
func (f *failingPaperFetcher) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock failing S2"}
}
func (f *failingPaperFetcher) Scholarly(_ context.Context, _ search.AcademicSearchParams) ([]search.AcademicResult, error) {
	return nil, f.err
}
func (f *failingPaperFetcher) FetchPaper(_ context.Context, _ string) (*search.AcademicResult, error) {
	return nil, f.err
}

// notFoundPaperFetcher implements search.AcademicProvider + search.PaperFetcher,
// with FetchPaper always returning (nil, nil) — mirroring Semantic Scholar's own
// "no record for this ID" convention (internal/search/semanticscholar.go's
// FetchPaper normalizes an upstream 404 to (nil, nil), never an error).
type notFoundPaperFetcher struct{}

func (f *notFoundPaperFetcher) Name() string { return "semanticscholar" }
func (f *notFoundPaperFetcher) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock S2 with no record for any ID"}
}
func (f *notFoundPaperFetcher) Scholarly(_ context.Context, _ search.AcademicSearchParams) ([]search.AcademicResult, error) {
	return nil, nil
}
func (f *notFoundPaperFetcher) FetchPaper(_ context.Context, _ string) (*search.AcademicResult, error) {
	return nil, nil
}

// callPaperFulltext calls paper_fulltext through the in-memory MCP client and
// returns the parsed result (or fails the test on a tool-level error).
func callPaperFulltext(t *testing.T, deps Dependencies, args map[string]any) map[string]any {
	t.Helper()
	ctx := context.Background()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "paper_fulltext", Arguments: args})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Content[0].(*mcp.TextContent).Text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return out
}

// TestPaperFulltextURLPath: a direct (non-arXiv) URL scrapes as-is with no metadata lookup —
// source:"direct-url", no authors/doi/abstract fields.
func TestPaperFulltextURLPath(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>A Paper</title></head><body><article><p>` +
			"Some paper content that is long enough to extract cleanly for the test." +
			`</p></article></body></html>`))
	}))
	defer page.Close()

	deps := scrapeTestDeps()
	out := callPaperFulltext(t, deps, map[string]any{"identifier": page.URL})

	if out["source"] != "direct-url" {
		t.Errorf("source = %v, want direct-url", out["source"])
	}
	if out["resolvedUrl"] != page.URL {
		t.Errorf("resolvedUrl = %v, want %v", out["resolvedUrl"], page.URL)
	}
	if _, present := out["doi"]; present {
		t.Error("direct-url path must not carry metadata fields")
	}
	if out["trust"] != "untrusted-external-content" {
		t.Errorf("trust marker missing: %v", out["trust"])
	}
}

// TestPaperFulltextDirectURLCitationTitle guards #854: a direct URL uses the
// scraped page title in the citation, and falls back to the URL host when the
// page has none, so the title slot is never blank.
func TestPaperFulltextDirectURLCitationTitle(t *testing.T) {
	const body = "Some paper content that is long enough to extract cleanly for the test."
	tests := []struct {
		name         string
		html         string
		wantTitle    string
		wantAPATitle string
		wantMissing  bool
	}{
		{
			name:         "scraped title is used",
			html:         `<html><head><title>A Paper</title></head><body><article><p>` + body + `</p></article></body></html>`,
			wantTitle:    "A Paper",
			wantAPATitle: " A Paper. ",
		},
		{
			name:         "no title falls back to host",
			html:         `<html><body><article><p>` + body + `</p></article></body></html>`,
			wantTitle:    "",
			wantAPATitle: " 127.0.0.1. ",
			wantMissing:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(tt.html))
			}))
			defer page.Close()

			out := callPaperFulltext(t, scrapeTestDeps(), map[string]any{"identifier": page.URL})

			if got, _ := out["title"].(string); got != tt.wantTitle {
				t.Errorf("title = %q, want %q", got, tt.wantTitle)
			}
			cit, _ := out["citation"].(map[string]any)
			formatted, _ := cit["formatted"].(map[string]any)
			apa, _ := formatted["apa"].(string)
			if !strings.Contains(apa, tt.wantAPATitle) {
				t.Errorf("APA = %q, want it to contain %q", apa, tt.wantAPATitle)
			}
			meta, _ := cit["metadata"].(map[string]any)
			if got, _ := meta["title"].(string); got != tt.wantTitle {
				t.Errorf("citation.metadata.title = %q, want raw %q", got, tt.wantTitle)
			}
			if _, flagged := out["metadataIncomplete"]; flagged != tt.wantMissing {
				t.Errorf("metadataIncomplete present = %v, want %v", flagged, tt.wantMissing)
			}
		})
	}
}

// TestPaperFulltextEmptyIdentifier: an empty/whitespace identifier is a
// validation error, not a panic or an upstream call.
func TestPaperFulltextEmptyIdentifier(t *testing.T) {
	ctx := context.Background()
	deps := scrapeTestDeps()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "paper_fulltext", Arguments: map[string]any{"identifier": "   "}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected a validation error for an empty identifier")
	}
}

// TestPaperFulltextDOIFallback exercises the graceful-degradation path: the
// only AcademicProvider wired into setupTestDeps (mockAcademicProvider, keyed
// "openalex") does NOT implement PaperFetcher, so a DOI identifier must fall
// back to the doi.org redirect rather than error.
func TestPaperFulltextDOIFallback(t *testing.T) {
	deps := setupTestDeps()
	if _, ok := deps.AcademicProviders["openalex"].(search.PaperFetcher); ok {
		t.Fatal("precondition: mockAcademicProvider must NOT implement PaperFetcher")
	}

	url, _, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "10.1038/nature12373")
	if errResult != nil {
		t.Fatalf("unexpected error result: %+v", errResult)
	}
	if fetchErr != nil {
		t.Fatalf("unexpected fetch error: %v", fetchErr)
	}
	if url != "https://doi.org/10.1038/nature12373" {
		t.Errorf("resolved URL = %q, want the doi.org redirect", url)
	}
}

// TestPaperFulltextNoFetcherNoDOI: a bare (non-URL, non-DOI) identifier with no
// PaperFetcher configured has no URL to fall back to — a validation error, not
// a panic.
func TestPaperFulltextNoFetcherNoDOI(t *testing.T) {
	deps := setupTestDeps()
	ctx := context.Background()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "paper_fulltext", Arguments: map[string]any{"identifier": "abc123"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected a validation error when no PaperFetcher is configured and the identifier has no URL fallback")
	}
}

// TestPaperFulltextWithMockS2 is the full happy path: a DOI resolves via a
// stubbed Semantic Scholar provider to an open-access PDF URL, which is then
// scraped, and the returned metadata is overlaid onto the output.
func TestPaperFulltextWithMockS2(t *testing.T) {
	pdf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Original PDF Title</title></head><body><article><p>` +
			"Full text of the open access paper, long enough to extract cleanly here." +
			`</p></article></body></html>`))
	}))
	defer pdf.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"paperId":"abc","externalIds":{"DOI":"10.1038/nature12373"},"title":"A Study","venue":"Nature","year":2013,"citationCount":100,"isOpenAccess":true,"openAccessPdf":{"url":"` + pdf.URL + `"},"tldr":{"text":"Summary."},"authors":[{"name":"A. Smith"}],"abstract":"Long abstract."}`))
	}))
	defer s2.Close()

	s2Provider := search.NewSemanticScholarProvider("", search.Deps{
		HTTPClient: http.DefaultClient,
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	s2Provider.SetBaseURL(s2.URL)

	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": s2Provider}

	out := callPaperFulltext(t, deps, map[string]any{"identifier": "10.1038/nature12373"})

	if out["source"] != "semanticscholar" {
		t.Errorf("source = %v, want semanticscholar", out["source"])
	}
	if out["resolvedUrl"] != pdf.URL {
		t.Errorf("resolvedUrl = %v, want the OA PDF URL %v", out["resolvedUrl"], pdf.URL)
	}
	if out["doi"] != "10.1038/nature12373" {
		t.Errorf("doi = %v", out["doi"])
	}
	if out["title"] != "A Study" {
		t.Errorf("title should come from Semantic Scholar metadata, got %v", out["title"])
	}
	if out["tldr"] != "Summary." {
		t.Errorf("tldr = %v", out["tldr"])
	}
	if out["citationCount"] != float64(100) {
		t.Errorf("citationCount = %v", out["citationCount"])
	}
	if out["trust"] != "untrusted-external-content" {
		t.Errorf("trust marker missing: %v", out["trust"])
	}
}

// TestPaperFulltextUnpaywallFallback proves the #533 fix: when the Semantic
// Scholar fetcher resolves a DOI but has no PDF URL of its own, paper_fulltext
// must fall back to deps.OAResolver (Unpaywall) instead of degrading straight
// to the S2 landing page — mirroring the enrichment academic_search already
// performs via search.EnrichOpenAccess.
func TestPaperFulltextUnpaywallFallback(t *testing.T) {
	pdf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>OA Copy</title></head><body><article><p>` +
			"Full text served from the Unpaywall-resolved open access location." +
			`</p></article></body></html>`))
	}))
	defer pdf.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Semantic Scholar knows the paper but has no openAccessPdf of its own.
		_, _ = w.Write([]byte(`{"paperId":"abc","externalIds":{"DOI":"10.1038/nature12373"},"title":"A Study","year":2013,"isOpenAccess":false}`))
	}))
	defer s2.Close()

	s2Provider := search.NewSemanticScholarProvider("", search.Deps{
		HTTPClient: http.DefaultClient,
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	s2Provider.SetBaseURL(s2.URL)

	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": s2Provider}
	deps.OAResolver = &mockOAResolver{oa: true, pdfURL: pdf.URL, found: true}

	out := callPaperFulltext(t, deps, map[string]any{"identifier": "10.1038/nature12373"})

	if out["resolvedUrl"] != pdf.URL {
		t.Errorf("resolvedUrl = %v, want the Unpaywall-resolved PDF URL %v", out["resolvedUrl"], pdf.URL)
	}
	if out["openAccess"] != true {
		t.Errorf("openAccess = %v, want true (Unpaywall found an OA copy)", out["openAccess"])
	}
	if out["source"] != "semanticscholar" {
		t.Errorf("source = %v, want semanticscholar", out["source"])
	}
}

// TestPaperFulltextUnpaywallFallbackWhenS2HasNoRecord proves the #601 fix: when
// Semantic Scholar has NO record at all for the DOI (FetchPaper returns
// (nil, nil), its documented "not found" convention — e.g. an arXiv-minted DOI
// S2 never indexed), paper_fulltext must still attempt an Unpaywall lookup on
// the extracted DOI directly, rather than skipping straight to the bare
// doi.org redirect with no metadata. Before the #601 fix, the Unpaywall
// fallback added for #533 was reachable only inside the `result != nil`
// branch, so this case never consulted deps.OAResolver at all.
func TestPaperFulltextUnpaywallFallbackWhenS2HasNoRecord(t *testing.T) {
	pdf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>OA Copy</title></head><body><article><p>` +
			"Full text served from the Unpaywall-resolved open access location, found even though Semantic Scholar has no record of this DOI at all." +
			`</p></article></body></html>`))
	}))
	defer pdf.Close()

	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": &notFoundPaperFetcher{}}
	deps.OAResolver = &mockOAResolver{oa: true, pdfURL: pdf.URL, found: true}

	out := callPaperFulltext(t, deps, map[string]any{"identifier": "10.48550/arXiv.1706.03762"})

	if out["resolvedUrl"] != pdf.URL {
		t.Errorf("resolvedUrl = %v, want the Unpaywall-resolved PDF URL %v (must not degrade straight to the doi.org redirect)", out["resolvedUrl"], pdf.URL)
	}
	if out["source"] == "direct-url" {
		t.Errorf("source = %v, want something other than the bare direct-url fallback now that Unpaywall resolved a PDF", out["source"])
	}
	if out["doi"] != "10.48550/arxiv.1706.03762" {
		t.Errorf("doi = %v, want the extracted (lowercased) DOI to be surfaced", out["doi"])
	}
	if out["openAccess"] != true {
		t.Errorf("openAccess = %v, want true (Unpaywall found an OA copy)", out["openAccess"])
	}
}

// TestPaperFulltextUnpaywallNeverOverwritesExistingPDFUrl proves the fallback
// never overwrites a fetcher-supplied PDFUrl — Unpaywall is consulted only
// when the fetcher's own metadata has none.
func TestPaperFulltextUnpaywallNeverOverwritesExistingPDFUrl(t *testing.T) {
	s2PDF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>S2 Copy</title></head><body><article><p>` +
			"Full text served from the Semantic Scholar PDF URL, not Unpaywall's." +
			`</p></article></body></html>`))
	}))
	defer s2PDF.Close()

	unpaywallPDF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer unpaywallPDF.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"paperId":"abc","externalIds":{"DOI":"10.1038/nature12373"},"title":"A Study","year":2013,"isOpenAccess":true,"openAccessPdf":{"url":"` + s2PDF.URL + `"}}`))
	}))
	defer s2.Close()

	s2Provider := search.NewSemanticScholarProvider("", search.Deps{
		HTTPClient: http.DefaultClient,
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	s2Provider.SetBaseURL(s2.URL)

	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": s2Provider}
	deps.OAResolver = &mockOAResolver{oa: true, pdfURL: unpaywallPDF.URL, found: true}

	out := callPaperFulltext(t, deps, map[string]any{"identifier": "10.1038/nature12373"})

	if out["resolvedUrl"] != s2PDF.URL {
		t.Errorf("resolvedUrl = %v, want the Semantic Scholar PDF URL %v (must not be overwritten by Unpaywall)", out["resolvedUrl"], s2PDF.URL)
	}
}

// TestPaperFulltextUpstreamErrorNotMisclassifiedAsConfigError: a bare (non-DOI)
// identifier whose PaperFetcher call fails with a genuine upstream error (rate
// limit) must surface as an upstream/rate-limited error, not the generic
// "no provider configured" config_error — the two are not the same failure.
func TestPaperFulltextUpstreamErrorNotMisclassifiedAsConfigError(t *testing.T) {
	deps := setupTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{
		"semanticscholar": &failingPaperFetcher{err: errors.New("rate limited: 429")},
	}

	ctx := context.Background()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "paper_fulltext", Arguments: map[string]any{"identifier": "abc123"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected an error result for an upstream FetchPaper failure")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(strings.ToLower(text), "rate limit") {
		t.Errorf("expected a rate-limit error message, got: %s", text)
	}
	if strings.Contains(strings.ToLower(text), "no semantic scholar provider is configured") {
		t.Errorf("upstream failure must not be reported as a config gap, got: %s", text)
	}
}

// TestPaperFulltextDOIUpstreamErrorStillDegradesButErrIsNotLost verifies the DOI
// path still falls back to the doi.org redirect on an upstream FetchPaper
// failure (existing graceful-degradation contract), while resolvePaperURL
// itself surfaces the error to the caller for audit/metrics visibility.
func TestPaperFulltextDOIUpstreamErrorStillDegradesButErrIsNotLost(t *testing.T) {
	deps := setupTestDeps()
	wantErr := errors.New("upstream 500")
	deps.AcademicProviders = map[string]search.AcademicProvider{
		"semanticscholar": &failingPaperFetcher{err: wantErr},
	}

	url, meta, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "10.1038/nature12373")
	if errResult != nil {
		t.Fatalf("unexpected error result: %+v", errResult)
	}
	if url != "https://doi.org/10.1038/nature12373" {
		t.Errorf("resolved URL = %q, want the doi.org redirect", url)
	}
	if meta != nil {
		t.Errorf("meta = %+v, want nil (fetch failed)", meta)
	}
	if fetchErr == nil {
		t.Fatal("expected fetchErr to be surfaced instead of silently dropped")
	}
}

// TestPaperFulltextOpenAlexMetadataFallback proves the #658 fix: when
// Semantic Scholar has no record at all for a DOI, resolvePaperURL must
// consult an exact-DOI OpenAlex lookup (via the DOIResolver capability) for
// bibliographic metadata, instead of degrading to a bare doi.org redirect with
// no title/authors at all — which previously produced a placeholder
// "(n.d.)."-style citation despite a resolvable record existing elsewhere.
func TestPaperFulltextOpenAlexMetadataFallback(t *testing.T) {
	deps := setupTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{
		"semanticscholar": &notFoundPaperFetcher{},
		"openalex":        &mockAcademicProvider{},
	}

	url, meta, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "10.1234/x")
	if errResult != nil {
		t.Fatalf("unexpected error result: %+v", errResult)
	}
	if fetchErr != nil {
		t.Fatalf("unexpected fetch error: %v", fetchErr)
	}
	if url != "https://doi.org/10.1234/x" {
		t.Errorf("url = %q, want the doi.org redirect (OpenAlex record has no PDFUrl)", url)
	}
	if meta == nil {
		t.Fatal("meta = nil, want the OpenAlex record (before the #658 fix, S2 having no record meant no metadata at all)")
	}
	if meta.Title != "Mock Paper" {
		t.Errorf("meta.Title = %q, want the OpenAlex-resolved title", meta.Title)
	}
	if meta.Source != "openalex" {
		t.Errorf("meta.Source = %q, want openalex", meta.Source)
	}
}

// TestPaperFulltextOALivenessFallthrough proves the #657 fix: when the
// fetcher's own cached PDFUrl candidate is dead, resolvePaperURL must fall
// through to the next OA candidate (here, Unpaywall's live pick) rather than
// returning the dead URL unconditionally.
func TestPaperFulltextOALivenessFallthrough(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dead.Close()
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer live.Close()
	wb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"archived_snapshots":{"closest":{"available":false}}}`))
	}))
	defer wb.Close()

	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"paperId":"abc","externalIds":{"DOI":"10.1038/nature12373"},"title":"A Study","year":2013,"isOpenAccess":true,"openAccessPdf":{"url":"` + dead.URL + `"}}`))
	}))
	defer s2.Close()

	s2Provider := search.NewSemanticScholarProvider("", search.Deps{
		HTTPClient: http.DefaultClient,
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	s2Provider.SetBaseURL(s2.URL)

	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": s2Provider}
	deps.OAResolver = &mockOAResolver{oa: true, pdfURL: live.URL, found: true}
	lv := scraper.NewLinkVerifier(scraper.LinkVerifierConfig{AllowPrivateIPs: true})
	lv.SetWaybackBase(wb.URL)
	deps.LinkVerifier = lv

	url, meta, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "10.1038/nature12373")
	if errResult != nil {
		t.Fatalf("unexpected error result: %+v", errResult)
	}
	if fetchErr != nil {
		t.Fatalf("unexpected fetch error: %v", fetchErr)
	}
	if url != live.URL {
		t.Errorf("url = %q, want the live Unpaywall candidate %q (must fall through the dead S2 PDF)", url, live.URL)
	}
	if meta == nil || meta.PDFUrl != live.URL {
		t.Errorf("meta.PDFUrl = %v, want %q (output must agree with resolvedUrl)", meta, live.URL)
	}
}

// TestPaperFulltextMetadataIncomplete proves the #658 fix's flag half: when
// title, author, and publish date are all empty (no metadata source had
// anything at all), the tool must surface metadataIncomplete:true rather than
// letting a placeholder "(n.d.)."-style citation pass as a complete one.
func TestPaperFulltextMetadataIncomplete(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>` +
			"Content with no title tag, no author meta, and no publish-date meta at all." +
			`</p></article></body></html>`))
	}))
	defer page.Close()

	deps := scrapeTestDeps()
	out := callPaperFulltext(t, deps, map[string]any{"identifier": page.URL})

	if out["title"] != "" {
		t.Fatalf("precondition: title = %v, want empty (page has no <title>)", out["title"])
	}
	if out["metadataIncomplete"] != true {
		t.Errorf("metadataIncomplete = %v, want true", out["metadataIncomplete"])
	}
}

// TestPaperFulltextIdentifierTooLarge: an identifier beyond the size cap is a
// validation error, not a call into any provider.
func TestPaperFulltextIdentifierTooLarge(t *testing.T) {
	ctx := context.Background()
	deps := scrapeTestDeps()
	srv := createTestServer(deps)
	client := connectTestClient(ctx, t, srv)
	defer client.Close()

	huge := strings.Repeat("a", maxPaperFulltextIdentifierBytes+1)
	res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "paper_fulltext", Arguments: map[string]any{"identifier": huge}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected a validation error for an oversized identifier")
	}
}

func TestArxivDOIFromURL(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"https://arxiv.org/abs/1706.03762", "10.48550/arXiv.1706.03762"},
		{"https://arxiv.org/pdf/1706.03762", "10.48550/arXiv.1706.03762"},
		{"https://arxiv.org/pdf/1706.03762.pdf", "10.48550/arXiv.1706.03762"},
		{"https://arxiv.org/pdf/1706.03762v7", "10.48550/arXiv.1706.03762"},
		{"https://www.arxiv.org/abs/2005.14165v2", "10.48550/arXiv.2005.14165"},
		{"https://arxiv.org/abs/hep-th/9901001", "10.48550/arXiv.hep-th/9901001"},
		{"https://arxiv.org/abs/math.GT/0309136v1", "10.48550/arXiv.math.GT/0309136"},
		{"https://arxiv.org/abs/1706.03762/", "10.48550/arXiv.1706.03762"},
		{"https://arxiv.org/pdf/1706.03762v7/", "10.48550/arXiv.1706.03762"},
		{"https://arxiv.org/list/cs.AI/recent", ""},
		{"https://arxiv.org/abs/not-an-id", ""},
		{"https://arxiv.org/abs/", ""},
		{"https://evil.example/arxiv.org/abs/1706.03762", ""},
		{"https://notarxiv.org/abs/1706.03762", ""},
		{"https://example.com/paper.pdf", ""},
		{"not a url", ""},
	}
	for _, tt := range tests {
		if got := arxivDOIFromURL(tt.in); got != tt.want {
			t.Errorf("arxivDOIFromURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// arxivResolver resolves only the arXiv DOI of "Attention Is All You Need".
type arxivResolver struct{ mockAcademicProvider }

func (arxivResolver) ResolveByDOI(_ context.Context, doi string) (*search.AcademicResult, error) {
	if doi == "10.48550/arXiv.1706.03762" {
		return &search.AcademicResult{Title: "Attention Is All You Need", DOI: doi, Source: "openalex"}, nil
	}
	return nil, nil
}

// A direct arXiv URL is scraped as given and enriched with the record for its
// arXiv DOI, so a PDF with no title of its own still gets a real title. Any
// other URL gets no metadata lookup.
func TestPaperFulltextArxivURLMetadata(t *testing.T) {
	deps := setupTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": &arxivResolver{}}

	url, meta, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "https://arxiv.org/pdf/1706.03762v7")
	if errResult != nil || fetchErr != nil {
		t.Fatalf("unexpected result: %+v / %v", errResult, fetchErr)
	}
	if url != "https://arxiv.org/pdf/1706.03762v7" {
		t.Errorf("url = %q, want the URL as given", url)
	}
	if meta == nil || meta.Title != "Attention Is All You Need" {
		t.Fatalf("meta = %+v, want the record resolved through the arXiv DOI", meta)
	}

	_, meta, _, _ = resolvePaperURL(context.Background(), deps, "https://example.com/paper.pdf")
	if meta != nil {
		t.Errorf("non-arXiv URL got metadata: %+v", meta)
	}
}

// flakyArxivResolver resolves the Attention paper's arXiv DOI with authors and
// a year, but only while down is false.
type flakyArxivResolver struct {
	mockAcademicProvider
	down    atomic.Bool
	authors []string
}

func (r *flakyArxivResolver) ResolveByDOI(_ context.Context, doi string) (*search.AcademicResult, error) {
	if r.down.Load() || doi != "10.48550/arXiv.1706.03762" {
		return nil, nil
	}
	return &search.AcademicResult{Title: "Attention Is All You Need", DOI: doi, Year: 2017, Authors: r.authors, Source: "openalex"}, nil
}

// arxivPaperURL serves a scraped page on an arxiv.org host name, so the arXiv
// DOI lookup runs against the fake resolver.
func arxivPaperURL(t *testing.T) string {
	t.Helper()
	useFakeDNS(t, "arxiv.org")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>The dominant sequence transduction models are based on complex recurrent networks.</p></article></body></html>`))
	}))
	t.Cleanup(page.Close)
	_, port, _ := net.SplitHostPort(page.Listener.Addr().String())
	return "http://arxiv.org:" + port + "/pdf/1706.03762v7"
}

func apaOf(out map[string]any) string {
	cit, _ := out["citation"].(map[string]any)
	formatted, _ := cit["formatted"].(map[string]any)
	apa, _ := formatted["apa"].(string)
	return apa
}

// #866: the citation takes its authors and year from the resolved record, not
// the page, which carries neither.
func TestPaperFulltextCitationUsesRecordAuthorsAndYear(t *testing.T) {
	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": &flakyArxivResolver{authors: []string{"Ashish Vaswani", "Noam Shazeer"}}}
	out := callPaperFulltext(t, deps, map[string]any{"identifier": arxivPaperURL(t)})

	apa := apaOf(out)
	if !strings.HasPrefix(apa, "Vaswani, A., & Shazeer, N. (2017). Attention Is All You Need.") {
		t.Errorf("APA = %q", apa)
	}
	if _, flagged := out["metadataIncomplete"]; flagged {
		t.Error("a citation with record authors must not be flagged incomplete")
	}
}

// #866: a record with no authors or year keeps the page-only output.
func TestPaperFulltextCitationRecordWithoutAuthorsKeepsPageValues(t *testing.T) {
	author, date := citationAuthorDate(&search.AcademicResult{Title: "T"}, "Page Author", "2020-01-02")
	if author != "Page Author" || date != "2020-01-02" {
		t.Errorf("got (%q, %q), want the page values", author, date)
	}
	author, date = citationAuthorDate(nil, "Page Author", "2020-01-02")
	if author != "Page Author" || date != "2020-01-02" {
		t.Errorf("nil record: got (%q, %q), want the page values", author, date)
	}
	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": &flakyArxivResolver{}}
	out := callPaperFulltext(t, deps, map[string]any{"identifier": arxivPaperURL(t)})
	if apa := apaOf(out); !strings.HasPrefix(apa, "(2017). Attention Is All You Need.") {
		t.Errorf("APA = %q, want no author slot", apa)
	}
}

// #865: a result whose arXiv record lookup failed is not cached, so the next
// call retries the lookup and returns full metadata.
func TestPaperFulltextDoesNotCacheFailedRecordLookup(t *testing.T) {
	resolver := &flakyArxivResolver{authors: []string{"Ashish Vaswani"}}
	deps := scrapeTestDeps()
	deps.Cache = newMapCache()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": resolver}
	url := arxivPaperURL(t)

	resolver.down.Store(true)
	first := callPaperFulltext(t, deps, map[string]any{"identifier": url})
	if first["metadataIncomplete"] != true {
		t.Fatalf("lookup down: want metadataIncomplete, got %v", first)
	}

	resolver.down.Store(false)
	second := callPaperFulltext(t, deps, map[string]any{"identifier": url})
	if second["title"] != "Attention Is All You Need" || second["metadataIncomplete"] != nil {
		t.Errorf("after recovery: title=%v incomplete=%v", second["title"], second["metadataIncomplete"])
	}

	// A complete result is cached.
	resolver.down.Store(true)
	third := callPaperFulltext(t, deps, map[string]any{"identifier": url})
	if third["title"] != "Attention Is All You Need" {
		t.Errorf("complete result must be served from cache, got title %v", third["title"])
	}
}

func TestRecordLookupFailed(t *testing.T) {
	t.Parallel()
	rec := &search.AcademicResult{}
	cases := []struct {
		name string
		url  string
		meta *search.AcademicResult
		err  error
		want bool
	}{
		{"arxiv, no record", "https://arxiv.org/abs/1706.03762", nil, nil, true},
		{"arxiv, record", "https://arxiv.org/abs/1706.03762", rec, nil, false},
		{"other URL, no record", "https://example.com/p.pdf", nil, nil, false},
		{"doi fetch error, no record", "https://doi.org/10.1/x", nil, errors.New("rate limited"), true},
		{"doi fetch error, record from fallback", "https://doi.org/10.1/x", rec, errors.New("rate limited"), false},
	}
	for _, c := range cases {
		if got := recordLookupFailed(c.url, c.meta, c.err); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// scrape_page on an arXiv URL takes title, authors and year from the paper's
// record, as paper_fulltext does. A PDF has no metadata of its own.
func TestScrapePageArxivURLCitationUsesRecord(t *testing.T) {
	deps := scrapeTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": &flakyArxivResolver{authors: []string{"Ashish Vaswani", "Noam Shazeer"}}}
	out := callScrapeDOI(t, deps, arxivPaperURL(t), "")

	if apa := apaOf(out); !strings.HasPrefix(apa, "Vaswani, A., & Shazeer, N. (2017). Attention Is All You Need.") {
		t.Errorf("APA = %q", apa)
	}
}

// A failed record lookup must not pin a bare citation in the cache: once the
// resolver recovers, the next call gets the full citation.
func TestScrapePageArxivLookupFailureIsNotCached(t *testing.T) {
	resolver := &flakyArxivResolver{authors: []string{"Ashish Vaswani"}}
	resolver.down.Store(true)
	deps := scrapeTestDeps()
	deps.Cache = newMapCache()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": resolver}
	url := arxivPaperURL(t)

	first := callScrapeDOI(t, deps, url, "")
	if strings.Contains(apaOf(first), "Attention Is All You Need") {
		t.Fatalf("lookup was down, but the citation has the title: %q", apaOf(first))
	}
	resolver.down.Store(false)
	second := callScrapeDOI(t, deps, url, "")
	if !strings.Contains(apaOf(second), "Attention Is All You Need") {
		t.Errorf("second call served the stale citation: %q", apaOf(second))
	}
}

// TestArxivIDFromIdentifier: only arXiv-shaped values are taken as arXiv IDs.
func TestArxivIDFromIdentifier(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"arXiv:1706.03762":      "1706.03762",
		"arxiv:1706.03762v5":    "1706.03762",
		" ARXIV: 1706.03762 ":   "1706.03762",
		"1706.03762":            "1706.03762",
		"2301.01234v2":          "2301.01234",
		"hep-th/9901001":        "hep-th/9901001",
		"arXiv:math.GT/0309136": "math.GT/0309136",
		"10.1038/nature14539":   "",
		"abc123":                "",
		"1706.037":              "",
		"arXiv:":                "",
		"":                      "",
	} {
		if got := arxivIDFromIdentifier(in); got != want {
			t.Errorf("arxivIDFromIdentifier(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestResolvePaperURLArxivIDSurvivesSemanticScholar: an arXiv ID resolves to its
// PDF URL when Semantic Scholar is rate limited, has no record, or is not
// configured. Seen live: a rate-limited Semantic Scholar failed
// paper_fulltext("arXiv:1706.03762") with no fallback.
func TestResolvePaperURLArxivIDSurvivesSemanticScholar(t *testing.T) {
	t.Parallel()
	rateLimited := errors.New("rate limited: 429")
	for _, tc := range []struct {
		name    string
		fetcher search.AcademicProvider
		wantErr bool
	}{
		{"rate limited", &failingPaperFetcher{err: rateLimited}, true},
		{"no record", &notFoundPaperFetcher{}, false},
		{"not configured", nil, false},
	} {
		for _, id := range []string{"arXiv:1706.03762", "1706.03762", "arxiv:1706.03762v5"} {
			t.Run(tc.name+" "+id, func(t *testing.T) {
				t.Parallel()
				deps := setupTestDeps()
				deps.AcademicProviders = map[string]search.AcademicProvider{}
				if tc.fetcher != nil {
					deps.AcademicProviders["semanticscholar"] = tc.fetcher
				}
				u, _, errResult, fetchErr := resolvePaperURL(context.Background(), deps, id)
				if errResult != nil {
					t.Fatalf("errResult = %v, want a URL", errResult)
				}
				if u != "https://arxiv.org/pdf/1706.03762" {
					t.Errorf("url = %q, want the arXiv PDF URL", u)
				}
				if (fetchErr != nil) != tc.wantErr {
					t.Errorf("fetchErr = %v, want error=%v (kept as an audit signal)", fetchErr, tc.wantErr)
				}
			})
		}
	}
}

// TestResolvePaperURLNonArxivStillFails: the fallback is only for arXiv IDs.
// An unknown paper ID with a failing fetcher is still an upstream error.
func TestResolvePaperURLNonArxivStillFails(t *testing.T) {
	t.Parallel()
	deps := setupTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{
		"semanticscholar": &failingPaperFetcher{err: errors.New("rate limited: 429")},
	}
	u, _, errResult, fetchErr := resolvePaperURL(context.Background(), deps, "abc123")
	if u != "" || errResult != nil || fetchErr == nil {
		t.Errorf("url=%q errResult=%v fetchErr=%v, want an empty URL and the upstream error", u, errResult, fetchErr)
	}
}

// recordingPaperFetcher returns a fixed record and remembers the ID it was asked for.
type recordingPaperFetcher struct {
	mu  sync.Mutex
	id  string
	rec *search.AcademicResult
}

func (f *recordingPaperFetcher) Name() string { return "semanticscholar" }
func (f *recordingPaperFetcher) Metadata() search.ProviderMeta {
	return search.ProviderMeta{Regions: []string{"*"}, RateClass: "free", Description: "mock S2 that records the lookup ID"}
}
func (f *recordingPaperFetcher) Scholarly(_ context.Context, _ search.AcademicSearchParams) ([]search.AcademicResult, error) {
	return nil, nil
}
func (f *recordingPaperFetcher) FetchPaper(_ context.Context, id string) (*search.AcademicResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id = id
	return f.rec, nil
}
func (f *recordingPaperFetcher) lookedUp() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.id
}

func depsWithFetcher(f search.AcademicProvider) Dependencies {
	deps := setupTestDeps()
	deps.AcademicProviders = map[string]search.AcademicProvider{"semanticscholar": f}
	return deps
}

// TestResolvePaperURLArxivLookupUsesSemanticScholarIDForm: Semantic Scholar
// knows an arXiv paper as ARXIV:<id>. A prefix or version typed by the caller
// made it miss (404 for arxiv:1706.03762v5).
func TestResolvePaperURLArxivLookupUsesSemanticScholarIDForm(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"arXiv:1706.03762", "1706.03762", "arxiv:1706.03762v5"} {
		f := &recordingPaperFetcher{}
		_, _, _, _ = resolvePaperURL(context.Background(), depsWithFetcher(f), in)
		if got := f.lookedUp(); got != "ARXIV:1706.03762" {
			t.Errorf("%q: Semantic Scholar was asked for %q, want ARXIV:1706.03762", in, got)
		}
	}
	// Other IDs are passed through unchanged.
	f := &recordingPaperFetcher{}
	_, _, _, _ = resolvePaperURL(context.Background(), depsWithFetcher(f), "abc123")
	if got := f.lookedUp(); got != "abc123" {
		t.Errorf("a plain paper ID was sent as %q, want abc123", got)
	}
}

// TestResolvePaperURLArxivPrefersFreePDFOverLandingPage: a Semantic Scholar
// record with no open-access PDF points at the publisher's page (doi.org). An
// arXiv ID has a free PDF, so that is scraped, and the record is kept as the
// metadata.
func TestResolvePaperURLArxivPrefersFreePDFOverLandingPage(t *testing.T) {
	t.Parallel()
	rec := &search.AcademicResult{Title: "Attention Is All You Need", URL: "https://doi.org/10.5555/3295222.3295349", Source: "semanticscholar"}
	u, meta, errResult, fetchErr := resolvePaperURL(context.Background(), depsWithFetcher(&recordingPaperFetcher{rec: rec}), "arXiv:1706.03762")
	if errResult != nil || fetchErr != nil {
		t.Fatalf("errResult = %v, fetchErr = %v", errResult, fetchErr)
	}
	if u != "https://arxiv.org/pdf/1706.03762" {
		t.Errorf("url = %q, want the free arXiv PDF, not the publisher page", u)
	}
	if meta == nil || meta.Title != rec.Title {
		t.Errorf("meta = %+v, want the Semantic Scholar record kept", meta)
	}
	// A record that already has an open-access PDF keeps using it.
	rec2 := &search.AcademicResult{Title: "T", URL: "https://example.org/landing", PDFUrl: "https://example.org/paper.pdf"}
	u2, _, _, _ := resolvePaperURL(context.Background(), depsWithFetcher(&recordingPaperFetcher{rec: rec2}), "arXiv:1706.03762")
	if u2 != "https://example.org/paper.pdf" {
		t.Errorf("url = %q, want the record's own PDF", u2)
	}
}

// TestResolvePaperURLArxivFallbackKeepsRecord: when the arXiv DOI lookup finds
// nothing, the Semantic Scholar record is still returned as metadata.
func TestResolvePaperURLArxivFallbackKeepsRecord(t *testing.T) {
	t.Parallel()
	rec := &search.AcademicResult{Title: "From Semantic Scholar"}
	_, meta, _, _ := resolvePaperURL(context.Background(), depsWithFetcher(&recordingPaperFetcher{rec: rec}), "arXiv:1706.03762")
	if meta == nil || meta.Title != rec.Title {
		t.Errorf("meta = %+v, want the Semantic Scholar record kept", meta)
	}
}
