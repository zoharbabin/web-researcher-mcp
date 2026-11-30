package search

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

func contextHTTPProvider(t *testing.T, key string, handler http.HandlerFunc) *ContextDevProvider {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	provider := NewContextDevProvider(key, newTestDeps(server.Client()))
	provider.baseURL = server.URL
	return provider
}

func contextResultResponse(w http.ResponseWriter, results string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"partial":false,"results":%s}`, results)
}

func TestContextDevWebRequestHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, timeRange, freshness string }{
		{"default", "", ""}, {"day", "day", "last_24_hours"},
		{"week", "week", "last_week"}, {"month", "month", "last_month"}, {"year", "year", "last_year"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/web/search" || r.URL.RawQuery != "" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("missing native authorization/content type")
				}
				var body struct {
					Query      string   `json:"query"`
					NumResults int      `json:"numResults"`
					Country    string   `json:"country"`
					Languages  []string `json:"languages"`
					Freshness  string   `json:"freshness"`
					Highlights struct {
						Enabled       bool `json:"enabled"`
						MaxCharacters int  `json:"maxCharacters"`
					} `json:"highlightsOptions"`
					Timeout struct {
						Milliseconds int    `json:"milliseconds"`
						Behavior     string `json:"behavior"`
					} `json:"timeoutOpts"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.Query != `"Go concurrency" site:go.dev` || body.NumResults != 3 || body.Country != "us" || len(body.Languages) != 1 || body.Languages[0] != "en" || body.Freshness != tc.freshness {
					t.Errorf("incorrect request mapping: %+v", body)
				}
				if !body.Highlights.Enabled || body.Highlights.MaxCharacters != 1000 || body.Timeout.Milliseconds != 25000 || body.Timeout.Behavior != "fail" {
					t.Errorf("unexpected content/deadline contract: %+v", body)
				}
				contextResultResponse(w, `[{"title":"Go","url":"https://go.dev/doc/","highlights":{"code":"SUCCESS","highlights":[" A passage "," Second passage "]}}]`)
			})
			rows, err := p.Web(context.Background(), WebSearchParams{Query: `"Go concurrency"`, Site: "go.dev", NumResults: 3, Country: "US", Language: "EN", TimeRange: tc.timeRange})
			if err != nil || len(rows) != 1 || rows[0].Snippet != "A passage\nSecond passage" {
				t.Fatalf("unexpected result: %+v, %v", rows, err)
			}
		})
	}
	t.Run("multiple sites", func(t *testing.T) {
		p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			want := BuildSitesQuery("Go", []string{"go.dev", "pkg.go.dev"})
			if body["query"] != want {
				t.Errorf("query=%v, want=%q", body["query"], want)
			}
			contextResultResponse(w, `[]`)
		})
		if _, err := p.Web(context.Background(), WebSearchParams{Query: "Go", Sites: []string{"go.dev", "pkg.go.dev"}, NumResults: 3}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestContextDevWebCountAndValidationHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		count, want int
	}{{"minimum", 1, 1}, {"native", 3, 3}, {"maximum", 100, 100}, {"overflow", 101, 100}, {"zero", 0, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					NumResults int `json:"numResults"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.NumResults != tc.want {
					t.Errorf("count=%d, want%d", body.NumResults, tc.want)
				}
				rows := make([]map[string]string, 105)
				for i := range rows {
					rows[i] = map[string]string{"title": "Go", "url": fmt.Sprintf("https://go.dev/%d", i)}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"results": rows})
			})
			rows, err := p.Web(context.Background(), WebSearchParams{Query: "Go", NumResults: tc.count})
			if err != nil || len(rows) != tc.want {
				t.Fatalf("returned%d, want%d, err=%v", len(rows), tc.want, err)
			}
		})
	}
	for _, tc := range []struct {
		name        string
		params      WebSearchParams
		wantRequest bool
	}{
		{"blank", WebSearchParams{Query: "  "}, false},
		{"too long", WebSearchParams{Query: strings.Repeat("x", 501)}, false},
		{"site pushes over limit", WebSearchParams{Query: strings.Repeat("x", 495), Site: "go.dev"}, false},
		{"unsupported freshness", WebSearchParams{Query: "Go", TimeRange: "hour"}, false},
		{"unicode boundary", WebSearchParams{Query: strings.Repeat("🧭", 500)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); contextResultResponse(w, `[]`) })
			_, err := p.Web(context.Background(), tc.params)
			if (err == nil) != tc.wantRequest || (calls.Load() > 0) != tc.wantRequest {
				t.Fatalf("calls=%d, err=%v", calls.Load(), err)
			}
		})
	}
}

func TestContextDevWebHighlightsHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, highlights, want string
		invalid                bool
	}{
		{"success", `{"code":"SUCCESS","highlights":[" Passage "]}`, "Passage", false},
		{"null object", `null`, "[Highlights unavailable; search description only.] Description", false},
		{"success null passages", `{"code":"SUCCESS","highlights":null}`, "[Highlights unavailable; search description only.] Description", false},
		{"success empty passages", `{"code":"SUCCESS","highlights":[]}`, "[Highlights unavailable; search description only.] Description", false},
		{"failed cannot supply passages", `{"code":"WEBSITE_NOT_FOUND","highlights":["not successful"]}`, "[Highlights unavailable; search description only.] Description", false},
		{"future status", `{"code":"FUTURE_STATUS","highlights":["not successful"]}`, "[Highlights unavailable; search description only.] Description", false},
		{"missing code", `{"highlights":["not successful"]}`, "", true},
		{"nonstring code", `{"code":42}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, _ *http.Request) {
				contextResultResponse(w, `[{"title":"Go","url":"https://go.dev/doc/","description":"Description","highlights":`+tc.highlights+`}]`)
			})
			rows, err := p.Web(context.Background(), WebSearchParams{Query: "Go", NumResults: 3})
			if tc.invalid {
				if err == nil {
					t.Fatal("expected invalid response")
				}
				return
			}
			if err != nil || len(rows) != 1 || rows[0].Snippet != tc.want {
				t.Fatalf("rows=%+v err=%v", rows, err)
			}
		})
	}
	t.Run("bounded unicode snippet", func(t *testing.T) {
		p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, _ *http.Request) {
			contextResultResponse(w, `[{"title":"Go","url":"https://go.dev/","highlights":{"code":"SUCCESS","highlights":["`+strings.Repeat("🧭", 1001)+`"]}}]`)
		})
		rows, err := p.Web(context.Background(), WebSearchParams{Query: "Go"})
		if err != nil || len(rows) != 1 || len([]rune(rows[0].Snippet)) != 1000 {
			t.Fatalf("incorrect bounded snippet, err=%v", err)
		}
	})
}

func TestContextDevWebUsableRowsHTTP(t *testing.T) {
	t.Parallel()
	good := `{"title":"Go","url":"https://go.dev/doc/"}`
	for _, tc := range []struct {
		name, rows  string
		count, want int
		wantError   bool
	}{
		{"mixed invalid URL", `[{"title":"Bad","url":"javascript:alert(1)"},` + good + `]`, 3, 1, false},
		{"mixed empty title", `[{"title":"  ","url":"https://go.dev/"},` + good + `]`, 3, 1, false},
		{"bad before requested limit", `[{"title":"Bad","url":"file:///tmp/a"},` + good + `]`, 1, 1, false},
		{"all invalid URL", `[{"title":"Bad","url":"https://user:secret@example.com/"},{"title":"Bad","url":":bad"}]`, 3, 0, true},
		{"all empty title", `[{"title":"","url":"https://go.dev/"}]`, 3, 0, true},
		{"legitimate empty", `[]`, 3, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := contextHTTPProvider(t, "fixture-key", func(w http.ResponseWriter, _ *http.Request) { contextResultResponse(w, tc.rows) })
			rows, err := p.Web(context.Background(), WebSearchParams{Query: "Go", NumResults: tc.count})
			if (err != nil) != tc.wantError || len(rows) != tc.want {
				t.Fatalf("rows=%d want=%d err=%v", len(rows), tc.want, err)
			}
		})
	}
}

func TestContextDevWebErrorsHTTP(t *testing.T) {
	t.Parallel()
	key := "fixture-secret-'\"-canary"
	for _, tc := range []struct {
		name, body string
		status     int
		rateLimit  bool
	}{
		{"partial", `{"partial":true,"results":[]}`, 200, false},
		{"partial null", `{"partial":null,"results":[]}`, 200, false},
		{"partial malformed", `{"partial":"false","results":[]}`, 200, false},
		{"malformed JSON", `{`, 200, false},
		{"missing results", `{}`, 200, false},
		{"null results", `{"results":null}`, 200, false},
		{"rate limit", "provider-body-" + key, 429, true},
		{"unauthorized", "provider-body-" + key, 401, false},
		{"provider failure", "provider-body-" + key, 503, false},
		{"over body limit", strings.Repeat(" ", 5*1024*1024+1), 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := contextHTTPProvider(t, key, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := p.Web(context.Background(), WebSearchParams{Query: "Go"})
			if err == nil {
				t.Fatal("expected error")
			}
			if errors.Is(err, circuit.ErrRateLimit) != tc.rateLimit {
				t.Fatalf("wrong rate-limit identity: %v", err)
			}
			escaped, _ := json.Marshal(key)
			for _, secret := range []string{key, string(escaped[1 : len(escaped)-1]), fmt.Sprintf("%q", key), base64.StdEncoding.EncodeToString([]byte(key)), url.QueryEscape(key)} {
				if strings.Contains(fmt.Sprintf("%+v", err), secret) {
					t.Error("credential leaked in error")
				}
			}
			if strings.Contains(err.Error(), "provider-body-") {
				t.Error("upstream payload leaked")
			}
		})
	}
	t.Run("exact body limit", func(t *testing.T) {
		body := `{"results":[]}`
		p := contextHTTPProvider(t, key, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body+strings.Repeat(" ", 5*1024*1024-len(body)))
		})
		if _, err := p.Web(context.Background(), WebSearchParams{Query: "Go"}); err != nil {
			t.Fatal(err)
		}
	})
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprintf("redirect%d", status), func(t *testing.T) {
			t.Parallel()
			var targetCalls atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetCalls.Add(1); contextResultResponse(w, `[]`) }))
			defer target.Close()
			p := contextHTTPProvider(t, key, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, status) })
			_, err := p.Web(context.Background(), WebSearchParams{Query: "Go"})
			if err == nil || targetCalls.Load() != 0 {
				t.Fatalf("redirect followed or succeeded, hits=%d err=%v", targetCalls.Load(), err)
			}
		})
	}
	t.Run("closed HTTP peer", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		server.Close()
		p := NewContextDevProvider(key, newTestDeps(server.Client()))
		p.baseURL = server.URL
		_, err := p.Web(context.Background(), WebSearchParams{Query: "Go"})
		if err == nil || err.Error() != "context: API request failed" {
			t.Fatalf("unexpected transport error: %v", err)
		}
	})
	for _, bodyStarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel bodyStarted=%t", bodyStarted), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan struct{})
			p := contextHTTPProvider(t, key, func(w http.ResponseWriter, r *http.Request) {
				if bodyStarted {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"results":[`)
					w.(http.Flusher).Flush()
				}
				close(entered)
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
				}
			})
			go func() { <-entered; cancel() }()
			_, err := p.Web(ctx, WebSearchParams{Query: "Go"})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation identity lost: %v", err)
			}
		})
	}
	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		p := contextHTTPProvider(t, key, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		})
		_, err := p.Web(ctx, WebSearchParams{Query: "Go"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline identity lost: %v", err)
		}
	})
}
