package search

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

type monidCall struct {
	Method, Path, Auth string
	Provider           string         `json:"provider"`
	Endpoint           string         `json:"endpoint"`
	Input              map[string]any `json:"input"`
}

func (c monidCall) body() map[string]any {
	b, _ := c.Input["body"].(map[string]any)
	return b
}

// newMonidTest serves the given (status, body) replies in order, repeating the last.
func newMonidTest(t *testing.T, replies ...[2]any) (*MonidProvider, func() []monidCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []monidCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		c := monidCall{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization")}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &c)
		calls = append(calls, c)
		reply := replies[min(len(calls), len(replies))-1]
		w.WriteHeader(reply[0].(int))
		_, _ = io.WriteString(w, reply[1].(string))
	}))
	t.Cleanup(srv.Close)
	p := NewMonidProvider("test-key", Deps{HTTPClient: srv.Client(), Breaker: circuit.New(circuit.Config{})})
	p.SetBaseURL(srv.URL)
	p.poll = time.Millisecond
	return p, func() []monidCall { mu.Lock(); defer mu.Unlock(); return calls }
}

func completed(output string) [2]any {
	return [2]any{200, `{"runId":"r1","status":"COMPLETED","providerResponse":{"httpStatus":200},"output":` + output + `}`}
}

const monidPaidOutput = `{"results":[
 {"title":"Spec","link":"https://example.com/spec","snippet":"The spec.","published_date":"2026-12-01"},
 {"title":"No link","link":"","snippet":"dropped"},
 {"title":"Bad scheme","link":"javascript:alert(1)","snippet":"dropped"}]}`

func TestMonid_WebUsesPaidSearch(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(monidPaidOutput))
	got, err := p.Web(context.Background(), WebSearchParams{Query: "mcp", NumResults: 5, TimeRange: "week", Language: "en", Sites: []string{"a.com", "b.com"}, ExcludeTerms: "ads"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].URL != "https://example.com/spec" || got[0].DisplayLink != "example.com" || got[0].PublishedAt == "" {
		t.Fatalf("results = %+v", got)
	}
	c := calls()[0]
	if c.Method != "POST" || c.Path != "/v1/run" || c.Auth != "Bearer test-key" || c.Provider != "search1api" || c.Endpoint != "/search" {
		t.Errorf("call = %+v", c)
	}
	b := c.body()
	if b["max_results"] != float64(5) || b["time_range"] != "week" || b["language"] != "en" {
		t.Errorf("body = %v", b)
	}
	if sites, _ := b["include_sites"].([]any); len(sites) != 2 {
		t.Errorf("include_sites = %v", b["include_sites"])
	}
	if q, _ := b["query"].(string); strings.Contains(q, "site:") || !strings.Contains(q, "-ads") {
		t.Errorf("query = %q", q)
	}
}

func TestMonid_PathSiteStaysInQuery(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(`{"results":[]}`))
	if _, err := p.Web(context.Background(), WebSearchParams{Query: "go", Site: "reddit.com/r/golang"}); err != nil {
		t.Fatal(err)
	}
	b := calls()[0].body()
	if b["include_sites"] != nil || !strings.Contains(b["query"].(string), "site:reddit.com/r/golang") {
		t.Errorf("body = %v", b)
	}
}

func TestMonid_PlatformSites(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, site, output, endpoint, title, snippet string
		check                                        func(*testing.T, SearchResult)
	}{
		{
			name: "youtube", site: "www.youtube.com", endpoint: "/free/youtube/search",
			output: `{"videos":[{"title":"Intro","url":"https://www.youtube.com/watch?v=a","text":"About MCP","channel":{"name":"Chan"},"views":10,"durationSeconds":3725,"postedAt":"2026-07-01T00:00:00.000Z"}]}`,
			title:  "Intro", snippet: "Chan · 1:02:05 · About MCP",
			check: func(t *testing.T, r SearchResult) {
				if r.Engagement.ViewCount != 10 || !strings.HasPrefix(r.PublishedAt, "2026-07-01") {
					t.Errorf("result = %+v %+v", r, r.Engagement)
				}
			},
		},
		{
			name: "reddit", site: "reddit.com", endpoint: "/free/reddit/search",
			output: `{"posts":[{"title":"Which?","url":"https://www.reddit.com/r/mcp/comments/a","subreddit":"mcp","text":"Ask","likes":7,"comments":2}]}`,
			title:  "Which?", snippet: "r/mcp · Ask",
			check: func(t *testing.T, r SearchResult) {
				if r.Engagement.Points != 7 || r.Engagement.LikeCount != 0 || r.Engagement.CommentCount != 2 {
					t.Errorf("engagement = %+v", r.Engagement)
				}
			},
		},
		{
			name: "x", site: "twitter.com", endpoint: "/free/x/search",
			output: `{"posts":[{"url":"https://x.com/a/status/1","author":{"handle":"a"},"text":"Hello","likes":3,"reposts":4}]}`,
			title:  "Hello", snippet: "@a · Hello",
			check: func(t *testing.T, r SearchResult) {
				if r.Engagement.LikeCount != 3 || r.Engagement.RepostCount != 4 {
					t.Errorf("engagement = %+v", r.Engagement)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, calls := newMonidTest(t, completed(tc.output))
			got, err := p.Web(context.Background(), WebSearchParams{Query: "mcp", NumResults: 50, Site: tc.site})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Title != tc.title || got[0].Snippet != tc.snippet {
				t.Fatalf("results = %+v", got)
			}
			tc.check(t, got[0])
			c := calls()[0]
			if c.Provider != "sft" || c.Endpoint != tc.endpoint || c.body()["query"] != "mcp" {
				t.Errorf("call = %+v", c)
			}
			if limit := c.body()["limit"].(float64); limit > 20 {
				t.Errorf("limit = %v", limit)
			}
		})
	}
}

func TestMonid_PlatformWithTimeRangeUsesPaidSearch(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(`{"results":[]}`))
	if _, err := p.Web(context.Background(), WebSearchParams{Query: "mcp", Site: "x.com", TimeRange: "day"}); err != nil {
		t.Fatal(err)
	}
	c := calls()[0]
	if c.Provider != "search1api" || c.body()["search_service"] != "x" || c.body()["include_sites"] != nil {
		t.Errorf("call = %+v", c)
	}
}

func TestMonid_News(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(monidPaidOutput))
	got, err := p.News(context.Background(), NewsSearchParams{Query: "mcp", Freshness: "hour", Source: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Source != "example.com" || got[0].PublishedAt == "" {
		t.Fatalf("results = %+v", got)
	}
	c := calls()[0]
	if c.Endpoint != "/news" || c.body()["time_range"] != "day" || c.body()["max_results"] != float64(10) {
		t.Errorf("call = %+v", c)
	}
}

func TestMonid_PollsAsyncRun(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t,
		[2]any{202, `{"runId":"r9","status":"READY"}`},
		[2]any{200, `{"runId":"r9","status":"RUNNING"}`},
		completed(monidPaidOutput))
	got, err := p.Web(context.Background(), WebSearchParams{Query: "mcp"})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d results, err %v", len(got), err)
	}
	c := calls()
	if len(c) != 3 || c[1].Method != "GET" || c[1].Path != "/v1/runs/r9" {
		t.Errorf("calls = %+v", c)
	}
}

func TestMonid_PollStopsAtDeadline(t *testing.T) {
	t.Parallel()
	p, _ := newMonidTest(t, [2]any{202, `{"runId":"r9","status":"RUNNING"}`})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Web(ctx, WebSearchParams{Query: "mcp"}); err == nil {
		t.Fatal("expected a timeout error")
	}
}

func TestMonid_Errors(t *testing.T) {
	t.Parallel()
	upstream := func(status int) [2]any {
		return [2]any{status, `{"status":"COMPLETED","providerResponse":{"httpStatus":` + strconv.Itoa(status) + `}}`}
	}
	cases := []struct {
		name    string
		site    string
		reply   [2]any
		wantErr string
		is      error
	}{
		{name: "nothing found", reply: upstream(404)},
		{name: "upstream 500", reply: upstream(500), wantErr: "upstream source returned HTTP 500"},
		{name: "paid rate limit", reply: upstream(429), wantErr: "rate limited", is: circuit.ErrRateLimit},
		{name: "free limit", site: "x.com", reply: upstream(429), wantErr: "50 per hour and 200 per day", is: circuit.ErrNonTripping},
		{name: "bad key", reply: [2]any{401, `{"code":401,"message":"bad"}`}, wantErr: "HTTP 401"},
		{name: "empty wallet", reply: [2]any{402, `{}`}, wantErr: "wallet balance is too low", is: circuit.ErrNonTripping},
		{name: "platform 404", reply: [2]any{404, `{}`}, wantErr: "HTTP 404"},
		{name: "blocked", reply: [2]any{200, `{"status":"BLOCKED"}`}, wantErr: "blocked", is: circuit.ErrNonTripping},
		{name: "failed", reply: [2]any{200, `{"status":"FAILED"}`}, wantErr: `status "FAILED"`},
		{name: "not json", reply: [2]any{200, `<html>`}, wantErr: "parse response"},
		{name: "bad output", reply: completed(`[1]`), wantErr: "parse output"},
		{name: "redirect", reply: [2]any{302, ``}, wantErr: "HTTP 302"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, _ := newMonidTest(t, tc.reply)
			got, err := p.Web(context.Background(), WebSearchParams{Query: "mcp", Site: tc.site})
			if tc.wantErr == "" {
				if err != nil || len(got) != 0 {
					t.Fatalf("got %v, err %v; want empty and no error", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.HasPrefix(err.Error(), "monid:") {
				t.Fatalf("err = %v, want monid: ... %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "test-key") {
				t.Error("error leaks the API key")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("errors.Is(%v) = false", tc.is)
			}
		})
	}
}

func TestMonid_PaidFailuresDoNotBlockFreeSearch(t *testing.T) {
	t.Parallel()
	p, _ := newMonidTest(t,
		[2]any{429, `{"status":"COMPLETED","providerResponse":{"httpStatus":429}}`},
		completed(`{"posts":[{"url":"https://x.com/a/status/1","text":"Hello"}]}`))
	if _, err := p.Web(context.Background(), WebSearchParams{Query: "mcp"}); !errors.Is(err, circuit.ErrRateLimit) {
		t.Fatalf("paid search err = %v", err)
	}
	got, err := p.Web(context.Background(), WebSearchParams{Query: "mcp", Site: "x.com"})
	if err != nil || len(got) != 1 {
		t.Fatalf("free search after a paid 429: %d results, err %v", len(got), err)
	}
}

func TestMonid_LongFreeQueryStaysInLimit(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(`{"videos":[]}`))
	if _, err := p.Web(context.Background(), WebSearchParams{Query: strings.Repeat("é", 400), Site: "youtube.com"}); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(calls()[0].body()["query"].(string))); n != 200 {
		t.Errorf("query length = %d, want 200", n)
	}
}

func TestMonid_NewsSourceWithPath(t *testing.T) {
	t.Parallel()
	p, calls := newMonidTest(t, completed(`{"results":[]}`))
	if _, err := p.News(context.Background(), NewsSearchParams{Query: "mcp", Source: "reuters.com/world"}); err != nil {
		t.Fatal(err)
	}
	if b := calls()[0].body(); b["include_sites"] != nil || b["query"] != "mcp site:reuters.com/world" {
		t.Errorf("body = %v", b)
	}
}

func TestMonid_NeedsKeyAndIsExplicitOnly(t *testing.T) {
	t.Parallel()
	deps := Deps{HTTPClient: &http.Client{}, Breaker: circuit.New(circuit.Config{})}
	if NewProviderByName("monid", config.SearchConfig{}, deps) != nil {
		t.Error("built without a key")
	}
	if !ExplicitOnly("monid") || ExplicitOnly("brave") {
		t.Error("ExplicitOnly is wrong")
	}
	cfg, err := ParseRoutingConfig(`{"news":"brave"}`)
	if err != nil {
		t.Fatal(err)
	}
	ok := &successProvider{name: "brave"}
	r := NewRouter(map[string]Provider{"brave": ok, "monid": &successProvider{name: "monid"}}, RouterConfig{Routing: cfg})
	if got := r.priorityFor(OpWeb); len(got) != 1 || got[0] != "brave" {
		t.Errorf("implicit web priority = %v, want [brave]", got)
	}
}
