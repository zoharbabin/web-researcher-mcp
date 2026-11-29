package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

func newYouComTestProvider(t *testing.T, handler http.HandlerFunc) *YouComProvider {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	deps := Deps{
		HTTPClient: srv.Client(),
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5}),
	}
	p := NewYouComProvider("test-key", deps)
	p.SetBaseURL(srv.URL)
	return p
}

func TestYouComProvider_WebSearch(t *testing.T) {
	t.Parallel()

	p := newYouComTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		if got := r.Header.Get("X-API-Key"); got != "test-key" {
			t.Fatalf("X-API-Key = %q, want test-key", got)
		}
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "web-researcher-mcp/") {
			t.Fatalf("User-Agent = %q, want project User-Agent", ua)
		}

		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		if got := body["query"]; got != "golang testing site:example.com" {
			t.Fatalf("query = %v, want query with site operator", got)
		}
		if got := body["count"]; got != float64(10) {
			t.Fatalf("count = %v, want 10", got)
		}
		if got := body["freshness"]; got != "week" {
			t.Fatalf("freshness = %v, want week", got)
		}
		if got := body["country"]; got != "US" {
			t.Fatalf("country = %v, want US", got)
		}
		if got := body["language"]; got != "en" {
			t.Fatalf("language = %v, want en", got)
		}
		if got := body["safesearch"]; got != "strict" {
			t.Fatalf("safesearch = %v, want strict", got)
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": map[string]any{
				"web": []map[string]any{
					{
						"url":         "https://example.com/1",
						"title":       "First result",
						"description": "Primary description",
						"snippets":    []string{"Snippet one", "Snippet two"},
					},
				},
			},
		})
	})

	results, err := p.Web(context.Background(), WebSearchParams{
		Query:      "golang testing",
		NumResults: 10,
		TimeRange:  "week",
		Safe:       "high",
		Country:    "us",
		Language:   "en",
		Site:       "example.com",
	})
	if err != nil {
		t.Fatalf("Web() error = %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	got := results[0]
	if got.Title != "First result" || got.URL != "https://example.com/1" {
		t.Fatalf("result = %+v", got)
	}
	if got.Snippet != "Snippet one" {
		t.Fatalf("Snippet = %q, want Snippet one", got.Snippet)
	}
	if got.DisplayLink != "example.com" {
		t.Fatalf("DisplayLink = %q, want example.com", got.DisplayLink)
	}
	if len(got.ExtraSnippets) != 1 || got.ExtraSnippets[0] != "Snippet two" {
		t.Fatalf("ExtraSnippets = %#v, want [Snippet two]", got.ExtraSnippets)
	}
}

// TestYouComProvider_DoesNotServeNews (#914): the v1 search API has no news
// section, so You.com no longer declares news. News makes no request and
// returns nothing, and the Router leaves it out of news routing.
func TestYouComProvider_DoesNotServeNews(t *testing.T) {
	t.Parallel()

	var requests atomic.Int32
	p := newYouComTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"results": map[string]any{"web": []map[string]any{{"url": "https://example.com", "title": "x"}}}})
	})

	if Supports(p, OpNews) {
		t.Error("You.com must not declare news: the API returns no news section")
	}
	if !Supports(p, OpWeb) {
		t.Error("You.com must still declare web")
	}
	results, err := p.News(context.Background(), NewsSearchParams{Query: "example news", Freshness: "week"})
	if err != nil || results != nil {
		t.Errorf("News() = %v, %v, want nil, nil", results, err)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("News() made %d request(s), want none", n)
	}
}

// TestMapYouComSafeSearch is a regression test: the web_search tool's `safe`
// enum is off/medium/high (internal/tools/enums.go webSafeEnum), never
// "moderate" or "strict" — those were the mapper's original vocabulary and
// left "medium" (the tool's actual middle-tier value) unmatched, silently
// dropping the safesearch param instead of sending "moderate".
func TestMapYouComSafeSearch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"off", "off"},
		{"medium", "moderate"},
		{"moderate", "moderate"},
		{"high", "strict"},
		{"strict", "strict"},
		{"", ""},
		{"unknown", ""},
	}
	for _, c := range cases {
		if got := mapYouComSafeSearch(c.in); got != c.want {
			t.Errorf("mapYouComSafeSearch(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestYouComProvider_ImagesNoop(t *testing.T) {
	t.Parallel()

	p := NewYouComProvider("test-key", Deps{Breaker: circuit.New(circuit.Config{FailureThreshold: 5})})
	images, err := p.Images(context.Background(), ImageSearchParams{Query: "cats"})
	if err != nil {
		t.Fatalf("Images() error = %v", err)
	}
	if images != nil {
		t.Fatalf("Images() = %#v, want nil", images)
	}
}
