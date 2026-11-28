//go:build live

package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

// Run:
//
//	DEGOOG_URL=http://127.0.0.1:4444 DEGOOG_EMPTY_URL=http://127.0.0.1:4445 \
//	  go test -tags=live -run Degoog -count=1 ./internal/search/
//
// DEGOOG_URL is an instance with engines; DEGOOG_EMPTY_URL has none.

func degoogLiveClient() *http.Client { return &http.Client{Timeout: 60 * time.Second} }

func degoogLiveProvider(base string) *DegoogProvider {
	return NewDegoogProvider(base, os.Getenv("DEGOOG_API_KEY"), Deps{
		HTTPClient: degoogLiveClient(),
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
}

// degoogRawCount reads the raw /api/search reply for the same request the
// provider sends. The live test skips only when the instance itself returned
// nothing, so a broken mapper (which would drop every row) cannot pass by
// skipping.
func degoogRawCount(t *testing.T, base, query, typ string) int {
	t.Helper()
	q := url.Values{"q": {query}, "type": {typ}}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(base, "/")+"/api/search?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if k := os.Getenv("DEGOOG_API_KEY"); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := degoogLiveClient().Do(req)
	if err != nil {
		t.Fatalf("raw request: %v", err)
	}
	defer resp.Body.Close()
	var raw struct {
		Results       []json.RawMessage `json:"results"`
		EngineTimings []degoogTiming    `json:"engineTimings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("raw decode (HTTP %d): %v", resp.StatusCode, err)
	}
	t.Logf("raw %s: %d results, engines %+v", typ, len(raw.Results), raw.EngineTimings)
	return len(raw.Results)
}

func degoogAbsHTTP(t *testing.T, field, v string) {
	t.Helper()
	if absHTTPURL(v) == "" {
		t.Errorf("%s %q is not an absolute http(s) URL", field, v)
	}
	if strings.Contains(v, "/api/proxy/") {
		t.Errorf("%s %q is an instance proxy path", field, v)
	}
}

func TestDegoogProviderLive(t *testing.T) {
	base := os.Getenv("DEGOOG_URL")
	if base == "" {
		t.Skip("DEGOOG_URL not set")
	}
	p := degoogLiveProvider(base)
	ctx := context.Background()

	t.Run("web", func(t *testing.T) {
		const query = "golang context package"
		if degoogRawCount(t, base, query, "web") == 0 {
			t.Skip("instance returned no raw web results (upstream engines blocked)")
		}
		res, err := p.Web(ctx, WebSearchParams{Query: query, NumResults: 5})
		if err != nil {
			t.Fatalf("raw reply had results but the provider failed: %v", err)
		}
		if len(res) == 0 || len(res) > 5 {
			t.Fatalf("want 1 to 5 results, got %d", len(res))
		}
		for _, r := range res {
			degoogAbsHTTP(t, "URL", r.URL)
			if r.Title == "" {
				t.Errorf("empty title for %s", r.URL)
			}
		}
	})

	t.Run("images", func(t *testing.T) {
		const query = "red bicycle"
		if degoogRawCount(t, base, query, "images") == 0 {
			t.Skip("instance returned no raw image results (upstream engines blocked or answered empty)")
		}
		res, err := p.Images(ctx, ImageSearchParams{Query: query, NumResults: 5})
		if err != nil {
			t.Fatalf("raw reply had results but the provider failed: %v", err)
		}
		if len(res) == 0 {
			t.Fatal("raw reply had results but no image was mapped (proxy decoding broken?)")
		}
		for _, r := range res {
			degoogAbsHTTP(t, "Link", r.Link)
			if r.ThumbnailLink != "" {
				degoogAbsHTTP(t, "ThumbnailLink", r.ThumbnailLink)
			}
		}
	})

	t.Run("news", func(t *testing.T) {
		const query = "federal reserve"
		if degoogRawCount(t, base, query, "news") == 0 {
			t.Skip("instance returned no raw news results (upstream engines blocked)")
		}
		res, err := p.News(ctx, NewsSearchParams{Query: query, NumResults: 5})
		if err != nil {
			t.Fatalf("raw reply had results but the provider failed: %v", err)
		}
		if len(res) == 0 {
			t.Fatal("raw reply had results but no news was mapped")
		}
		withSource := 0
		for _, r := range res {
			degoogAbsHTTP(t, "URL", r.URL)
			if r.Source != "" {
				withSource++
			}
		}
		if withSource == 0 {
			t.Error("no news result has a publisher source")
		}
	})
}

func TestDegoogProviderLiveNoEngines(t *testing.T) {
	base := os.Getenv("DEGOOG_EMPTY_URL")
	if base == "" {
		t.Skip("DEGOOG_EMPTY_URL not set")
	}
	p := degoogLiveProvider(base)
	ctx := context.Background()
	for _, op := range degoogOps {
		_, err := degoogRun(ctx, p, op, 5)
		want := "no engine ran for type " + degoogType(op)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", op, want, err)
		}
		if !errors.Is(err, circuit.ErrNonTripping) {
			t.Errorf("%s: no-engine error must not trip the breaker: %v", op, err)
		}
	}
	r := NewRouter(map[string]Provider{"degoog": p, "secondary": &successProvider{name: "secondary"}},
		RouterConfig{Routing: RoutingConfig{Default: []string{"degoog", "secondary"}}})
	for _, op := range degoogOps {
		ctx, trace := NewRoutingTrace(context.Background())
		if _, err := degoogRun(ctx, r, op, 5); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if d := trace.Decision(); d.ProviderUsed != "secondary" || !d.Fallback {
			t.Errorf("%s: want fallback to secondary, got %+v", op, d)
		}
	}
}
