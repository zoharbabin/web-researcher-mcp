package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// mixedNewsProvider returns a fixed mix of social-media and outlet results, so
// tests can assert news_search's per-article source-type classification (#524)
// without depending on a live provider.
type mixedNewsProvider struct{}

func (m *mixedNewsProvider) Web(_ context.Context, _ search.WebSearchParams) ([]search.SearchResult, error) {
	return nil, nil
}
func (m *mixedNewsProvider) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return nil, nil
}
func (m *mixedNewsProvider) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{
		{Title: "Fed holds rates", URL: "https://www.reuters.com/markets/fed-holds-rates", Source: "Reuters"},
		{Title: "Fed post", URL: "https://www.facebook.com/21WFMJ/posts/federal-reserve-keeps-interest-rates-unchanged", Source: "www.facebook.com"},
		{Title: "Fed clip", URL: "https://www.instagram.com/p/DbkmBryDYBJ/", Source: "www.instagram.com"},
	}, nil
}
func (m *mixedNewsProvider) Name() string { return "mixed" }

func TestNewsResultsSourceTypeSocialMedia(t *testing.T) {
	articles := classifyNewsResults([]search.NewsResult{
		{Title: "Fed post", URL: "https://www.facebook.com/21WFMJ/posts/federal-reserve-keeps-interest-rates-unchanged", Source: "www.facebook.com"},
		{Title: "Fed clip", URL: "https://www.instagram.com/p/DbkmBryDYBJ/", Source: "www.instagram.com"},
	})
	for _, a := range articles {
		if !a.IsSocialMedia {
			t.Errorf("expected %s to be flagged isSocialMedia, got false", a.URL)
		}
		if a.SourceType != "social_media" {
			t.Errorf("expected %s sourceType=social_media, got %q", a.URL, a.SourceType)
		}
	}
}

func TestNewsResultsSourceTypeRegularOutlet(t *testing.T) {
	articles := classifyNewsResults([]search.NewsResult{
		{Title: "Fed holds rates", URL: "https://www.reuters.com/markets/fed-holds-rates", Source: "Reuters"},
	})
	if len(articles) != 1 {
		t.Fatalf("expected 1 article, got %d", len(articles))
	}
	if articles[0].IsSocialMedia {
		t.Errorf("reuters.com must not be flagged isSocialMedia")
	}
	if articles[0].SourceType != "news_publication" {
		t.Errorf("expected sourceType=news_publication for reuters.com, got %q", articles[0].SourceType)
	}
}

// nonNewsGoogleProvider simulates Google returning results for a broad query
// under sort_by="date" where none of the pages are recognized news outlets —
// the exact failure signature reported in #642 (LSE ticker page, government
// authority page, bank careers page).
type nonNewsGoogleProvider struct{}

func (p *nonNewsGoogleProvider) Web(_ context.Context, _ search.WebSearchParams) ([]search.SearchResult, error) {
	return nil, nil
}
func (p *nonNewsGoogleProvider) Images(_ context.Context, _ search.ImageSearchParams) ([]search.ImageResult, error) {
	return nil, nil
}
func (p *nonNewsGoogleProvider) News(_ context.Context, _ search.NewsSearchParams) ([]search.NewsResult, error) {
	return []search.NewsResult{
		{Title: "FTSE 100 constituent page", URL: "https://www.londonstockexchange.com/stock/LSE/london-stock-exchange-group-plc", Source: "London Stock Exchange"},
		{Title: "GAFI Egypt investment authority", URL: "https://www.gafi.gov.eg/English/Pages/default.aspx", Source: "GAFI"},
		{Title: "Careers at Bank of America", URL: "https://careers.bankofamerica.com/en-us/job-search", Source: "Bank of America"},
	}, nil
}
func (p *nonNewsGoogleProvider) Name() string { return "google" }

func TestNewsSearchDateSortRelevanceWarning(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &nonNewsGoogleProvider{}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": "global markets", "time_range": "day", "sort_by": "date"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output struct {
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output.Warning == "" {
		t.Fatal("expected a warning for sort_by=date with no recognized-news results, got none")
	}
}

func TestNewsSearchNoWarningWhenRelevanceSort(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &nonNewsGoogleProvider{}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	// Default sort_by (relevance) must never trigger the #642 date-sort warning,
	// even with the same non-news result set.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": "global markets", "time_range": "day"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output struct {
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output.Warning != "" {
		t.Fatalf("expected no warning for default relevance sort, got %q", output.Warning)
	}
}

func TestNewsSearchNoWarningWhenNewsOutletPresent(t *testing.T) {
	articles := classifyNewsResults([]search.NewsResult{
		{Title: "Fed holds rates", URL: "https://www.reuters.com/markets/fed-holds-rates", Source: "Reuters"},
		{Title: "Unrelated corporate page", URL: "https://www.gafi.gov.eg/English/Pages/default.aspx", Source: "GAFI"},
	})
	if warning := newsDateSortRelevanceWarning("date", "google", articles); warning != "" {
		t.Errorf("expected no warning when a recognized news outlet is present, got %q", warning)
	}
}

func TestNewsSearchNoWarningWhenNotGoogle(t *testing.T) {
	articles := classifyNewsResults([]search.NewsResult{
		{Title: "Unrelated corporate page", URL: "https://www.gafi.gov.eg/English/Pages/default.aspx", Source: "GAFI"},
	})
	if warning := newsDateSortRelevanceWarning("date", "brave", articles); warning != "" {
		t.Errorf("expected no warning for non-Google provider (sort_by is ignored there), got %q", warning)
	}
}

// TestNewsHourGranularityWarning is the #665 regression test: Google's
// Custom Search API has no hour-level dateRestrict, so time_range="hour"
// silently maps to the same 24h window as "day" — the caller should be told,
// not left to notice the identical results on their own.
func TestNewsHourGranularityWarning(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		timeRange    string
		providerUsed string
		wantWarning  bool
	}{
		{"hour + google warns", "hour", "google", true},
		{"day + google does not warn", "day", "google", false},
		{"hour + brave does not warn", "hour", "brave", false},
		{"hour + youcom warns", "hour", "youcom", true},
		{"day + youcom does not warn", "day", "youcom", false},
		{"hour + degoog warns", "hour", "degoog", true},
		{"day + degoog does not warn", "day", "degoog", false},
		{"empty time_range + google does not warn", "", "google", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := newsHourGranularityWarning(c.timeRange, c.providerUsed)
			if c.wantWarning && got == "" {
				t.Errorf("expected a non-empty warning, got empty")
			}
			if !c.wantWarning && got != "" {
				t.Errorf("expected no warning, got %q", got)
			}
		})
	}
	// Brave News also has no hour filter, so the degoog warning must point at
	// a provider with a real hour cutoff instead.
	if got := newsHourGranularityWarning("hour", "degoog"); strings.Contains(got, "brave)") || !strings.Contains(got, "searchapi") {
		t.Errorf("degoog warning must recommend searchapi, not brave: %q", got)
	}
}

func TestNewsSearchToolSurfacesHourGranularityWarning(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &nonNewsGoogleProvider{}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": "climate change", "time_range": "hour"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output struct {
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if output.Warning == "" {
		t.Fatal("expected a warning for time_range=hour against google, got none")
	}
	if !strings.Contains(output.Warning, "hour") {
		t.Errorf("expected warning to mention the hour-granularity limitation, got %q", output.Warning)
	}
}

func TestNewsSearchToolSourceType(t *testing.T) {
	ctx := context.Background()
	deps := setupTestDeps()
	deps.Search = &mixedNewsProvider{}
	srv := createTestServer(deps)
	session := connectTestClient(ctx, t, srv)
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "news_search",
		Arguments: map[string]any{"query": "Federal Reserve interest rate decision", "time_range": "day", "num_results": float64(10)},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	var output struct {
		Articles []struct {
			URL           string `json:"url"`
			SourceType    string `json:"sourceType"`
			IsSocialMedia bool   `json:"isSocialMedia"`
		} `json:"articles"`
	}
	if err := json.Unmarshal([]byte(text), &output); err != nil {
		t.Fatalf("failed to parse output: %v", err)
	}
	if len(output.Articles) != 3 {
		t.Fatalf("expected 3 articles, got %d", len(output.Articles))
	}

	socialCount := 0
	for _, a := range output.Articles {
		if a.IsSocialMedia {
			socialCount++
			if a.SourceType != "social_media" {
				t.Errorf("article %s: isSocialMedia=true but sourceType=%q", a.URL, a.SourceType)
			}
		}
	}
	if socialCount != 2 {
		t.Errorf("expected 2 social-media articles flagged, got %d", socialCount)
	}
}
