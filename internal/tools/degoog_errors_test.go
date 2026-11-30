package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// TestDegoogErrorClassification runs real degoog provider errors through the
// tool layer's string checks. A query or an engine id must never change how
// the error is reported.
func TestDegoogErrorClassification(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "unauth":
			w.WriteHeader(401)
		case "banned":
			w.WriteHeader(403)
		case "busy":
			w.WriteHeader(429)
		case "lookalike":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"engineTimings":[{"id":"bing401","status":"blocked"},{"id":"quota429","status":"rate_limited"},{"id":"unauthorized","status":"captcha"}]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[],"engineTimings":[{"id":"reddit","status":"blocked"},{"id":"core","status":"captcha"}]}`))
		}
	}))
	t.Cleanup(ts.Close)
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()

	newP := func(base string) *search.DegoogProvider {
		return search.NewDegoogProvider(base, "", search.Deps{HTTPClient: ts.Client(), Breaker: circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60})})
	}
	cases := []struct {
		name      string
		base      string
		query     string
		auth      bool
		rateLimit bool
	}{
		{"instance down with 401k quota query", downURL, "401k rollover quota 429", false, false},
		{"401", ts.URL, "unauth", true, false},
		{"403 honeypot ban is not auth", ts.URL, "banned", false, false},
		{"429", ts.URL, "busy", false, true},
		{"engines named like providers", ts.URL, "engines", false, false},
		{"engine ids that look like auth and quota errors", ts.URL, "lookalike", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := newP(c.base).Web(context.Background(), search.WebSearchParams{Query: c.query})
			if err == nil {
				t.Fatal("want error")
			}
			if got := isAuthError(err); got != c.auth {
				t.Errorf("isAuthError = %v, want %v (%v)", got, c.auth, err)
			}
			if got := isRateLimitError(err); got != c.rateLimit {
				t.Errorf("isRateLimitError = %v, want %v (%v)", got, c.rateLimit, err)
			}
			if got := extractProviderName(err); got != "degoog" {
				t.Errorf("extractProviderName = %q, want degoog (%v)", got, err)
			}
		})
	}
}
