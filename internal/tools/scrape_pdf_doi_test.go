package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/razvandimescu/gopdf/pdf"

	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

const pdfPaperDOI = "10.1145/3292500.3330701"

// pdfDOIResolver resolves one DOI to a record with authors and a year, while
// down is false. calls counts every lookup.
type pdfDOIResolver struct {
	mockAcademicProvider
	down  atomic.Bool
	calls atomic.Int32
}

func (r *pdfDOIResolver) ResolveByDOI(_ context.Context, doi string) (*search.AcademicResult, error) {
	r.calls.Add(1)
	if r.down.Load() || !strings.EqualFold(doi, pdfPaperDOI) {
		return nil, nil
	}
	return &search.AcademicResult{
		Title: "Optuna: A Next-generation Hyperparameter Optimization Framework", DOI: doi, Year: 2019,
		Authors: []string{"Takuya Akiba", "Shotaro Sano"}, Source: "openalex",
	}, nil
}

// pdfServer serves a one-page PDF holding lines of text at a .pdf URL.
func pdfServer(t *testing.T, lines []string) string {
	t.Helper()
	c := pdf.NewCreator()
	page := c.NewPage(612, 792)
	page.SetFont("Helvetica", 10)
	for i, l := range lines {
		page.DrawText(72, 750-float64(i)*14, l)
	}
	data, err := c.Build()
	if err != nil {
		t.Fatalf("building fixture PDF: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/paper.pdf"
}

func pdfDOIDeps(r *pdfDOIResolver) Dependencies {
	deps := scrapeTestDeps()
	deps.Cache = newMapCache()
	deps.AcademicProviders = map[string]search.AcademicProvider{"openalex": r}
	return deps
}

var pdfPageWithDOI = []string{
	"Optuna: A Next-generation Hyperparameter Optimization Framework",
	"Proceedings of the 25th ACM SIGKDD Conference. https://doi.org/" + pdfPaperDOI + ".",
	"Hyperparameter search is central to modern machine learning practice.",
}

func TestPdfFirstPageDOI(t *testing.T) {
	t.Parallel()
	far := strings.Repeat("Some prose about the method and results. ", 200) // past page 1
	cases := []struct{ name, text, want string }{
		{"one DOI", "Paper\ndoi: 10.1145/3292500.3330701\nAbstract", "10.1145/3292500.3330701"},
		{"URL form, trailing period", "See https://doi.org/10.1145/3292500.3330701.", "10.1145/3292500.3330701"},
		{"trailing paren and comma", "(10.1145/3292500.3330701), more", "10.1145/3292500.3330701"},
		{"same DOI twice, mixed case", "10.1000/ABC.123 and again 10.1000/abc.123;", "10.1000/abc.123"},
		{"two distinct DOIs", "10.1145/3292500.3330701 cites 10.1038/nature14539", ""},
		{"none", "No identifier here, only 2019/05 and 10.5 dots.", ""},
		{"DOI after page 1", far + "10.1145/3292500.3330701", ""},
		{"raw PDF bytes", "%PDF-1.7 10.1145/3292500.3330701", ""},
	}
	for _, c := range cases {
		if got := pdfFirstPageDOI(c.text); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// A non-arXiv PDF with one DOI on page 1 gets authors and year from that
// DOI's record.
func TestScrapePagePDFCitationFromFirstPageDOI(t *testing.T) {
	r := &pdfDOIResolver{}
	out := callScrapeDOI(t, pdfDOIDeps(r), pdfServer(t, pdfPageWithDOI), "")
	apa := apaOf(out)
	if !strings.HasPrefix(apa, "Akiba, T., & Sano, S. (2019). Optuna: A Next-generation Hyperparameter Optimization Framework.") {
		t.Errorf("APA = %q", apa)
	}
}

// Several distinct DOIs (a reference list) or none leave the citation as it was
// and cost no lookup.
func TestScrapePagePDFCitationUnchangedWithoutSingleDOI(t *testing.T) {
	for name, lines := range map[string][]string{
		"several": {"A paper title", "Cites 10.1145/3292500.3330701 and 10.1038/nature14539 together."},
		"none":    {"A paper title", "No identifier is printed anywhere on this page."},
	} {
		r := &pdfDOIResolver{}
		out := callScrapeDOI(t, pdfDOIDeps(r), pdfServer(t, lines), "")
		if apa := apaOf(out); strings.Contains(apa, "Akiba") || strings.Contains(apa, "2019") {
			t.Errorf("%s: citation must not take the record: %q", name, apa)
		}
		if n := r.calls.Load(); n != 0 {
			t.Errorf("%s: %d lookups, want 0", name, n)
		}
	}
}

// A failed lookup is not cached: once the resolver recovers, the next call
// returns the full citation. A complete result is cached.
func TestScrapePagePDFDOILookupFailureIsNotCached(t *testing.T) {
	r := &pdfDOIResolver{}
	r.down.Store(true)
	deps := pdfDOIDeps(r)
	url := pdfServer(t, pdfPageWithDOI)

	if apa := apaOf(callScrapeDOI(t, deps, url, "")); strings.Contains(apa, "Akiba") {
		t.Fatalf("lookup was down, but the citation has the authors: %q", apa)
	}
	r.down.Store(false)
	if apa := apaOf(callScrapeDOI(t, deps, url, "")); !strings.Contains(apa, "Akiba") {
		t.Errorf("second call served the stale citation: %q", apa)
	}
	r.down.Store(true)
	if apa := apaOf(callScrapeDOI(t, deps, url, "")); !strings.Contains(apa, "Akiba") {
		t.Errorf("a complete result must be served from cache: %q", apa)
	}
}
