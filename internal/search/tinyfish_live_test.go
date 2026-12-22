//go:build live

// Live external-API integration test — excluded from the default suite
// (non-deterministic external dependency). Run with `make test-live`.
package search

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

func newTinyFishLiveProvider(t *testing.T, key string) *TinyFishProvider {
	t.Helper()
	return NewTinyFishProvider(key, Deps{
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
}

func TestTinyFishLiveIntegration(t *testing.T) {
	key := os.Getenv("TINYFISH_API_KEY")
	if key == "" {
		t.Skip("TINYFISH_API_KEY not set, skipping live integration test")
	}
	provider := newTinyFishLiveProvider(t, key)

	t.Run("web search returns results", func(t *testing.T) {
		results, err := provider.Web(context.Background(), WebSearchParams{
			Query: "Go programming language concurrency", NumResults: 3,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) == 0 || len(results) > 3 {
			t.Fatalf("want 1-3 results, got %d", len(results))
		}
		for _, r := range results {
			if r.Title == "" || !isHTTPURL(r.URL) || r.DisplayLink == "" {
				t.Errorf("incomplete result: %+v", r)
			}
		}
		t.Logf("first web result: %s — %s", results[0].Title, results[0].URL)
	})

	t.Run("site filter keeps results on the site", func(t *testing.T) {
		results, err := provider.Web(context.Background(), WebSearchParams{
			Query: "goroutines", Site: "go.dev", NumResults: 5,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) == 0 {
			t.Fatal("expected results")
		}
		for _, r := range results {
			if !strings.HasSuffix(r.DisplayLink, "go.dev") {
				t.Errorf("result outside go.dev: %s", r.URL)
			}
		}
	})

	t.Run("news search returns dated results", func(t *testing.T) {
		results, err := provider.News(context.Background(), NewsSearchParams{
			Query: "artificial intelligence", NumResults: 5, Freshness: "week",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(results) == 0 {
			t.Fatal("expected news results")
		}
		dated := 0
		for _, r := range results {
			if r.PublishedAt != "" {
				dated++
			}
			if r.Source == "" {
				t.Errorf("news result without source: %+v", r)
			}
		}
		if dated == 0 {
			t.Error("no news result carried a date")
		}
		t.Logf("got %d news results, %d dated", len(results), dated)
	})

	t.Run("bad key gives an auth hint without the key", func(t *testing.T) {
		bad := "tf-invalid-live-test-key"
		_, err := newTinyFishLiveProvider(t, bad).Web(context.Background(), WebSearchParams{Query: "test"})
		if err == nil || !strings.Contains(err.Error(), "check TINYFISH_API_KEY") {
			t.Fatalf("want an auth error, got %v", err)
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error contains the key: %v", err)
		}
		if errors.Is(err, circuit.ErrRateLimit) {
			t.Errorf("auth error must not look like a rate limit: %v", err)
		}
	})

	t.Run("images returns empty without error", func(t *testing.T) {
		results, err := provider.Images(context.Background(), ImageSearchParams{Query: "cats"})
		if err != nil || results != nil {
			t.Fatalf("want (nil, nil), got (%v, %v)", results, err)
		}
	})
}
