package search

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

const tinyfishTestKey = "tf-test-key-0123456789"

func newTinyFishTestProvider(t *testing.T, handler http.HandlerFunc) *TinyFishProvider {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	p := NewTinyFishProvider(tinyfishTestKey, Deps{
		HTTPClient: &http.Client{Timeout: 5 * time.Second},
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	p.SetBaseURL(srv.URL)
	return p
}

// tinyfishJSON returns a handler that records the request query and answers
// with the given status and body.
func tinyfishJSON(status int, body string, got *url.Values) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if got != nil {
			*got = r.URL.Query()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

const tinyfishWebBody = `{
	"query": "q",
	"results": [
		{"position": 1, "site_name": "go.dev", "title": "Effective Go", "snippet": "  Tips for writing clear Go.  ", "url": "https://go.dev/doc/effective_go"},
		{"position": 2, "site_name": "example.com", "title": "Dated", "snippet": "s", "url": "https://example.com/a", "date": "2026-05-12T10:00:00Z"},
		{"position": 3, "site_name": "example.com", "title": "Third", "snippet": "s", "url": "https://example.com/b"}
	],
	"total_results": 3,
	"page": 0
}`

func TestTinyFishName(t *testing.T) {
	p := NewTinyFishProvider("k", Deps{})
	if p.Name() != "tinyfish" {
		t.Fatalf("Name() = %q, want tinyfish", p.Name())
	}
	if p.baseURL != tinyfishBaseURL {
		t.Fatalf("default baseURL = %q", p.baseURL)
	}
}

func TestTinyFishWebRequest(t *testing.T) {
	t.Parallel()
	var gotMethod, gotKey, gotAuth, gotClient string
	var got url.Values
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotKey = r.Header.Get("X-API-Key")
		gotAuth = r.Header.Get("Authorization")
		gotClient = r.Header.Get("X-TF-Client-Name")
		tinyfishJSON(200, tinyfishWebBody, &got)(w, r)
	})

	_, err := p.Web(context.Background(), WebSearchParams{
		Query: "golang", NumResults: 5, Site: "go.dev", TimeRange: "week",
		Country: "de", Language: "de", Safe: "active", ExactTerms: "x", Offset: 10,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %s, want GET", gotMethod)
	}
	if gotKey != tinyfishTestKey {
		t.Errorf("X-API-Key = %q", gotKey)
	}
	if gotAuth != "" {
		t.Errorf("must not send Authorization, got %q", gotAuth)
	}
	if gotClient != "web-researcher-mcp" {
		t.Errorf("X-TF-Client-Name = %q, want web-researcher-mcp", gotClient)
	}
	want := url.Values{
		"query":           {"golang site:go.dev"},
		"location":        {"DE"},
		"language":        {"de"},
		"recency_minutes": {"10080"},
	}
	if got.Encode() != want.Encode() {
		t.Errorf("query params = %s, want %s", got.Encode(), want.Encode())
	}
}

func TestTinyFishWebSitesAndNoOptionalParams(t *testing.T) {
	t.Parallel()
	var got url.Values
	p := newTinyFishTestProvider(t, tinyfishJSON(200, tinyfishWebBody, &got))

	if _, err := p.Web(context.Background(), WebSearchParams{Query: "q", Sites: []string{"a.com", "b.org"}}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q := got.Get("query"); q != buildQuery(WebSearchParams{Query: "q", Sites: []string{"a.com", "b.org"}}) {
		t.Errorf("query = %q, want buildQuery output", q)
	}
	for _, k := range []string{"location", "language", "recency_minutes", "domain_type", "include_domains"} {
		if got.Has(k) {
			t.Errorf("unexpected param %s=%q", k, got.Get(k))
		}
	}
}

func TestTinyFishRecencyMinutes(t *testing.T) {
	t.Parallel()
	cases := map[string]int{"hour": 60, "day": 1440, "week": 10080, "month": 43200, "year": 525600, "": 0, "decade": 0}
	for in, want := range cases {
		if got := tinyfishRecencyMinutes(in); got != want {
			t.Errorf("tinyfishRecencyMinutes(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestTinyFishWebResponse(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(200, tinyfishWebBody, nil))

	results, err := p.Web(context.Background(), WebSearchParams{Query: "q", NumResults: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}
	r := results[0]
	if r.Title != "Effective Go" || r.URL != "https://go.dev/doc/effective_go" || r.DisplayLink != "go.dev" {
		t.Errorf("unexpected first result: %+v", r)
	}
	if r.Snippet != "Tips for writing clear Go." {
		t.Errorf("snippet not trimmed: %q", r.Snippet)
	}
	if r.PublishedAt != "" {
		t.Errorf("undated result got PublishedAt %q", r.PublishedAt)
	}
	if results[1].PublishedAt != "2026-05-12T10:00:00Z" {
		t.Errorf("PublishedAt = %q", results[1].PublishedAt)
	}
}

func TestTinyFishWebNumResults(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(200, tinyfishWebBody, nil))
	for _, tc := range []struct{ n, want int }{{1, 1}, {2, 2}, {0, 1}, {50, 3}} {
		results, err := p.Web(context.Background(), WebSearchParams{Query: "q", NumResults: tc.n})
		if err != nil {
			t.Fatalf("NumResults=%d: %v", tc.n, err)
		}
		if len(results) != tc.want {
			t.Errorf("NumResults=%d: got %d results, want %d", tc.n, len(results), tc.want)
		}
	}
}

func TestTinyFishSnippetCappedOnRuneBoundary(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", tinyfishMaxSnippetRunes+50)
	body := `{"results":[{"title":"T","url":"https://a.example/","snippet":"` + long + `"}]}`
	p := newTinyFishTestProvider(t, tinyfishJSON(200, body, nil))

	results, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	s := results[0].Snippet
	if n := len([]rune(s)); n != tinyfishMaxSnippetRunes {
		t.Errorf("snippet has %d runes, want %d", n, tinyfishMaxSnippetRunes)
	}
	if !strings.HasPrefix(long, s) {
		t.Error("snippet is not a prefix of the original")
	}
}

func TestTinyFishSkipsUnusableResults(t *testing.T) {
	t.Parallel()
	body := `{"results":[
		{"title":"No URL","url":""},
		{"title":"","url":"https://a.example/no-title"},
		{"title":"Not http","url":"ftp://a.example/file"},
		{"title":"Relative","url":"/path"},
		{"title":"User info","url":"https://user:pass@a.example/"},
		{"title":"Good","url":"https://good.example/"}
	]}`
	p := newTinyFishTestProvider(t, tinyfishJSON(200, body, nil))

	results, err := p.Web(context.Background(), WebSearchParams{Query: "q", NumResults: 10})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 1 || results[0].Title != "Good" {
		t.Fatalf("want only the good result, got %+v", results)
	}
}

func TestTinyFishAllResultsUnusable(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(200, `{"results":[{"title":"","url":"x"}]}`, nil))
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "no usable") {
		t.Fatalf("want a no-usable-results error, got %v", err)
	}
}

func TestTinyFishEmptyResultsIsNotAnError(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(200, `{"query":"q","results":[],"total_results":0,"page":0}`, nil))
	results, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err != nil || len(results) != 0 {
		t.Fatalf("want no results and no error, got %v, %v", results, err)
	}
}

func TestTinyFishInvalidResponse(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"not json":        `<html>oops</html>`,
		"missing results": `{"query":"q"}`,
	} {
		p := newTinyFishTestProvider(t, tinyfishJSON(200, body, nil))
		_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
		if err == nil || !strings.Contains(err.Error(), "invalid search response") {
			t.Errorf("%s: want invalid-response error, got %v", name, err)
		}
	}
}

func TestTinyFishNews(t *testing.T) {
	t.Parallel()
	var got url.Values
	body := `{"results":[
		{"title":"With publisher","url":"https://news.example/a","snippet":"s","date":"2026-12-09T18:00:00Z","publisher":"Example News"},
		{"title":"Host fallback","url":"https://www.other.example/b","snippet":"s","date":"12 hours ago"}
	]}`
	p := newTinyFishTestProvider(t, tinyfishJSON(200, body, &got))

	results, err := p.News(context.Background(), NewsSearchParams{
		Query: "ai", NumResults: 5, Freshness: "hour", Source: " reuters.com ", Country: "us", Language: "en", SortBy: "date",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := url.Values{
		"query":           {"ai"},
		"domain_type":     {"news"},
		"location":        {"US"},
		"language":        {"en"},
		"recency_minutes": {"60"},
		"include_domains": {"reuters.com"},
	}
	if got.Encode() != want.Encode() {
		t.Errorf("query params = %s, want %s", got.Encode(), want.Encode())
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0].Source != "Example News" || results[0].PublishedAt != "2026-12-09T18:00:00Z" {
		t.Errorf("unexpected first news result: %+v", results[0])
	}
	if results[1].Source != extractDisplayLink("https://www.other.example/b") {
		t.Errorf("Source fallback = %q", results[1].Source)
	}
	if results[1].PublishedAt == "" {
		t.Error("relative date was not normalized")
	}
}

func TestTinyFishImagesIsANoOp(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1) })
	results, err := p.Images(context.Background(), ImageSearchParams{Query: "cats"})
	if err != nil || results != nil {
		t.Fatalf("want (nil, nil), got (%v, %v)", results, err)
	}
	if calls.Load() != 0 {
		t.Error("Images must not call the API")
	}
	if Supports(p, OpImages) || !Supports(p, OpNews) {
		t.Error("SupportedOperations must be web + news")
	}
}

func TestTinyFishQueryLength(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		tinyfishJSON(200, tinyfishWebBody, nil)(w, r)
	})
	for _, q := range []string{"", "   ", strings.Repeat("a", tinyfishMaxQueryRunes+1)} {
		if _, err := p.Web(context.Background(), WebSearchParams{Query: q}); err == nil {
			t.Errorf("query of %d runes: want error", len([]rune(q)))
		}
	}
	if calls.Load() != 0 {
		t.Error("invalid queries must not reach the API")
	}
	// The limit counts runes, not bytes.
	if _, err := p.Web(context.Background(), WebSearchParams{Query: strings.Repeat("é", tinyfishMaxQueryRunes)}); err != nil {
		t.Errorf("2000-rune query rejected: %v", err)
	}
}

func TestTinyFishRateLimit(t *testing.T) {
	t.Parallel()
	t.Run("with Retry-After", func(t *testing.T) {
		p := newTinyFishTestProvider(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
		var rl *circuit.RateLimitError
		if !errors.As(err, &rl) || rl.After != 30*time.Second {
			t.Fatalf("want RateLimitError{30s}, got %v", err)
		}
		if !errors.Is(err, circuit.ErrRateLimit) {
			t.Errorf("error must match circuit.ErrRateLimit: %v", err)
		}
		if !strings.HasPrefix(err.Error(), "tinyfish:") {
			t.Errorf("error must carry the provider prefix: %v", err)
		}
	})
	t.Run("without Retry-After", func(t *testing.T) {
		p := newTinyFishTestProvider(t, tinyfishJSON(429, `{"error":{"code":"RATE_LIMITED"}}`, nil))
		_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
		if !errors.Is(err, circuit.ErrRateLimit) {
			t.Fatalf("want circuit.ErrRateLimit, got %v", err)
		}
	})
}

func TestTinyFishAuthError(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(401, `{"error":{"code":"INVALID_API_KEY","message":"Invalid or expired API key"}}`, nil))
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "check TINYFISH_API_KEY") {
		t.Fatalf("want an auth hint, got %v", err)
	}

	// 403 means the key was accepted but the request was refused, so no key hint.
	p = newTinyFishTestProvider(t, tinyfishJSON(403, `{"error":{"code":"FORBIDDEN","message":"m"},"request_id":"req-1"}`, nil))
	_, err = p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || err.Error() != "tinyfish: API returned HTTP 403 FORBIDDEN (request req-1)" {
		t.Fatalf("want the status, code and request id, got %v", err)
	}
}

func TestTinyFishErrorsCarryCodeNotPayload(t *testing.T) {
	t.Parallel()
	body := `{"error":{"code":"INVALID_INPUT","message":"Field \"query\": secret-looking upstream text"},"request_id":"0fbba71d-77fe-4c02-a844-b24f23c714e6"}`
	p := newTinyFishTestProvider(t, tinyfishJSON(400, body, nil))
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	for _, want := range []string{"tinyfish:", "HTTP 400", "INVALID_INPUT", "0fbba71d-77fe-4c02-a844-b24f23c714e6"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "secret-looking") {
		t.Errorf("error leaks the upstream message: %q", msg)
	}

	// A code with anything but [A-Za-z0-9_-] is dropped, not echoed.
	p = newTinyFishTestProvider(t, tinyfishJSON(500, `{"error":{"code":"<script>"},"request_id":"a b"}`, nil))
	_, err = p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || err.Error() != "tinyfish: API returned HTTP 500" {
		t.Errorf("want the bare status error, got %v", err)
	}
}

func TestTinyFishKeyNeverInErrors(t *testing.T) {
	t.Parallel()
	// Server echoes the key back in every possible place.
	echo := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			k := r.Header.Get("X-API-Key")
			w.Header().Set("Location", "https://evil.example/?k="+k)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + k + `","message":"` + k + `"},"request_id":"` + k + `"}`))
		}
	}
	for _, status := range []int{302, 400, 401, 403, 429, 500, 502} {
		p := newTinyFishTestProvider(t, echo(status))
		_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
		if err == nil {
			t.Errorf("HTTP %d: want an error", status)
			continue
		}
		if strings.Contains(err.Error(), tinyfishTestKey) {
			t.Errorf("HTTP %d: error contains the API key: %v", status, err)
		}
	}

	// Transport errors carry the request URL; the provider must not wrap them.
	p := NewTinyFishProvider(tinyfishTestKey, Deps{
		HTTPClient: &http.Client{Timeout: time.Second},
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	p.SetBaseURL("http://127.0.0.1:1")
	_, err := p.Web(context.Background(), WebSearchParams{Query: "private query"})
	if err == nil || err.Error() != "tinyfish: API request failed" {
		t.Errorf("want the opaque transport error, got %v", err)
	}
}

func TestTinyFishRedirectNotFollowed(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		_, _ = w.Write([]byte(tinyfishWebBody))
	}))
	t.Cleanup(target.Close)
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	})

	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("want an HTTP 302 error, got %v", err)
	}
	if followed.Load() != 0 {
		t.Error("redirect was followed")
	}
	if p.deps.HTTPClient.CheckRedirect != nil {
		t.Error("the shared HTTP client was modified")
	}
}

func TestTinyFishResponseTooLarge(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[{"title":"T","url":"https://a.example/","snippet":"`))
		_, _ = w.Write([]byte(strings.Repeat("a", tinyfishMaxResponseBytes)))
		_, _ = w.Write([]byte(`"}]}`))
	})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "bounded") {
		t.Fatalf("want a bounded-response error, got %v", err)
	}
}

func TestTinyFishContextCanceled(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.Web(ctx, WebSearchParams{Query: "q"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestTinyFishCircuitOpenCarriesPrefix(t *testing.T) {
	t.Parallel()
	p := newTinyFishTestProvider(t, tinyfishJSON(500, `{}`, nil))
	p.deps.Breaker = circuit.New(circuit.Config{FailureThreshold: 1, ResetTimeout: 60})
	_, _ = p.Web(context.Background(), WebSearchParams{Query: "q"})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if !errors.Is(err, circuit.ErrCircuitOpen) || !strings.HasPrefix(err.Error(), "tinyfish:") {
		t.Fatalf("want a prefixed circuit-open error, got %v", err)
	}
}

func TestSafeToken(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"INVALID_INPUT":         "INVALID_INPUT",
		"abc-123":               "abc-123",
		"":                      "",
		"has space":             "",
		"quote\"":               "",
		strings.Repeat("a", 65): "",
	} {
		if got := safeToken(in); got != want {
			t.Errorf("safeToken(%q) = %q, want %q", in, got, want)
		}
	}
}
