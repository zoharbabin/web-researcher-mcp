package search

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
)

// Fixtures follow the live /api/search shape seen on 2026-11-28, including
// fields this provider ignores (score, sources, favicon, seal, time,
// resultCount, errorReason, httpStatus), so unknown fields are proven harmless.

const (
	degoogImgOrig   = "https://tse2.mm.bing.net/th/id/OIP.2UGV_0os6dbsWU2AQwtREQHaEJ?r=0&pid=Api"
	degoogThumbOrig = "https://tse4.mm.bing.net/th/id/OIP.AU0ZMVm9AsXzdwRbtoPb7gHaE8?r=0&pid=Api"
)

func degoogProxy(orig string) string {
	return "/api/proxy/image?url=" + url.QueryEscape(orig) + "&sig=5cfc510be4710f19"
}

// degoogRow is one result in the live shape. imageURL and thumb are proxy
// paths when non-empty.
func degoogRow(title, link, snippet string) map[string]any {
	return map[string]any{
		"title": title, "url": link, "snippet": snippet, "content": snippet,
		"source": "DuckDuckGo", "score": 39, "sources": []string{"DuckDuckGo", "Bing"},
		"insecure": false, "isGif": false, "seal": "abc",
		"favicon": "/api/proxy/favicon?domain=example.com&sig=f0&s=64",
	}
}

func degoogTimingOK(id string, n int) map[string]any {
	return map[string]any{"name": "Engine " + id, "id": id, "time": 213, "resultCount": n, "status": "ok"}
}

func degoogTimingFail(id, status string) map[string]any {
	return map[string]any{
		"name": "Engine " + id, "id": id, "time": 10010, "resultCount": 0, "status": status,
		"errorReason": "upstream returned HTTP 403", "httpStatus": 403,
	}
}

func degoogBody(results []map[string]any, timings []map[string]any) string {
	if results == nil {
		results = []map[string]any{}
	}
	if timings == nil {
		timings = []map[string]any{}
	}
	b, _ := json.Marshal(map[string]any{
		"results": results, "query": "q", "type": "web", "totalTime": 900,
		"engineTimings": timings, "relatedSearches": []string{},
	})
	return string(b)
}

// degoogFixedRow is valid for every operation: an absolute page URL plus
// proxied image and thumbnail paths.
func degoogFixedRow() map[string]any {
	r := degoogRow("T", "https://page.example/a", "s")
	r["imageUrl"] = degoogProxy(degoogImgOrig)
	r["thumbnail"] = degoogProxy(degoogThumbOrig)
	return r
}

type degoogFake struct {
	mu    sync.Mutex
	reqs  []*http.Request
	calls atomic.Int32
	reply func(w http.ResponseWriter, r *http.Request)
}

func newDegoogFake(t *testing.T, reply func(w http.ResponseWriter, r *http.Request)) (*degoogFake, *httptest.Server) {
	t.Helper()
	f := &degoogFake{reply: reply}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Clone(context.Background()))
		f.mu.Unlock()
		f.reply(w, r)
	}))
	t.Cleanup(ts.Close)
	return f, ts
}

func (f *degoogFake) last(t *testing.T) *http.Request {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("fake degoog received no request")
	}
	return f.reqs[len(f.reqs)-1]
}

func jsonReply(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func newTestDegoog(base, key string) *DegoogProvider {
	return NewDegoogProvider(base, key, Deps{HTTPClient: http.DefaultClient, Breaker: circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60})})
}

// degoogRun calls one operation and returns the result count.
func degoogRun(ctx context.Context, p Provider, op Operation, n int) (int, error) {
	switch op {
	case OpImages:
		r, err := p.Images(ctx, ImageSearchParams{Query: "q", NumResults: n})
		return len(r), err
	case OpNews:
		r, err := p.News(ctx, NewsSearchParams{Query: "q", NumResults: n})
		return len(r), err
	default:
		r, err := p.Web(ctx, WebSearchParams{Query: "q", NumResults: n})
		return len(r), err
	}
}

func degoogType(op Operation) string {
	switch op {
	case OpImages:
		return "images"
	case OpNews:
		return "news"
	}
	return "web"
}

var degoogOps = []Operation{OpWeb, OpImages, OpNews}

func TestDegoogProvider_NameAndOperations(t *testing.T) {
	t.Parallel()
	p := newTestDegoog("http://h", "")
	if p.Name() != "degoog" {
		t.Errorf("Name() = %q", p.Name())
	}
	for _, op := range degoogOps {
		if !Supports(p, op) {
			t.Errorf("degoog must support %s", op)
		}
	}
}

func TestDegoogProvider_WebRequest(t *testing.T) {
	t.Parallel()
	f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogRow("T", "https://go.dev/x", "s")}, []map[string]any{degoogTimingOK("bing", 1)})))
	p := newTestDegoog(ts.URL, "")
	if _, err := p.Web(context.Background(), WebSearchParams{Query: "golang", Site: "go.dev", TimeRange: "week", Language: "en", Country: " us ", Safe: "high", Offset: 20}); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	q := r.URL.Query()
	if r.Method != http.MethodGet || r.URL.Path != "/api/search" {
		t.Errorf("got %s %s", r.Method, r.URL.Path)
	}
	want := map[string]string{"q": "golang site:go.dev", "type": "web", "time": "week", "lang": "en", "region": "us"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want) {
		t.Errorf("unexpected extra params: %v", q)
	}
	if r.Header.Get("Accept") != "application/json" {
		t.Errorf("Accept = %q", r.Header.Get("Accept"))
	}
	if r.Header.Get("Authorization") != "" {
		t.Error("Authorization must not be sent without a key")
	}
}

func TestDegoogProvider_ImageRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"off": "off", "medium": "moderate", "high": "on", "": "", "bogus": ""}
	for in, want := range cases {
		t.Run("safe="+in, func(t *testing.T) {
			t.Parallel()
			f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("ddg-images", 1)})))
			p := newTestDegoog(ts.URL, "")
			if _, err := p.Images(context.Background(), ImageSearchParams{Query: "cat", Safe: in, Size: "large", Type: "photo", Language: "fr", Country: "de"}); err != nil {
				t.Fatal(err)
			}
			q := f.last(t).URL.Query()
			if q.Get("type") != "images" || q.Get("q") != "cat" || q.Get("lang") != "fr" || q.Get("region") != "de" {
				t.Errorf("type=%q q=%q lang=%q region=%q", q.Get("type"), q.Get("q"), q.Get("lang"), q.Get("region"))
			}
			if _, ok := q["safeMode"]; ok != (want != "") || q.Get("safeMode") != want {
				t.Errorf("safeMode = %q (present %v), want %q", q.Get("safeMode"), ok, want)
			}
			for _, k := range []string{"time", "page", "imgSize", "imgType"} {
				if _, ok := q[k]; ok {
					t.Errorf("%s must not be sent", k)
				}
			}
			wantKeys := 4 // q, type, lang, region
			if want != "" {
				wantKeys++
			}
			if len(q) != wantKeys {
				t.Errorf("got %d params, want %d: %v", len(q), wantKeys, q)
			}
		})
	}
}

func TestDegoogProvider_NewsRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"hour": "day", "day": "day", "week": "week", "month": "month", "year": "year", "": "", "decade": ""}
	for in, want := range cases {
		t.Run("freshness="+in, func(t *testing.T) {
			t.Parallel()
			f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("ddg-news", 1)})))
			p := newTestDegoog(ts.URL, "")
			if _, err := p.News(context.Background(), NewsSearchParams{Query: "fed", Freshness: in, Safe: "strict", SortBy: "date", Offset: 3, Language: "fr", Country: "de"}); err != nil {
				t.Fatal(err)
			}
			q := f.last(t).URL.Query()
			if q.Get("type") != "news" || q.Get("q") != "fed" || q.Get("time") != want || q.Get("lang") != "fr" || q.Get("region") != "de" {
				t.Errorf("type=%q q=%q time=%q lang=%q region=%q, want time %q", q.Get("type"), q.Get("q"), q.Get("time"), q.Get("lang"), q.Get("region"), want)
			}
			for _, k := range []string{"safeMode", "page", "sort"} {
				if _, ok := q[k]; ok {
					t.Errorf("%s must not be sent", k)
				}
			}
			wantKeys := 4 // q, type, lang, region
			if want != "" {
				wantKeys++
			}
			if len(q) != wantKeys {
				t.Errorf("got %d params, want %d: %v", len(q), wantKeys, q)
			}
		})
	}
}

// A whitespace-only language and an empty country send neither param.
func TestDegoogProvider_BlankLangRegionNotSent(t *testing.T) {
	t.Parallel()
	f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("e", 1)})))
	p := newTestDegoog(ts.URL, "")
	for _, op := range degoogOps {
		var err error
		switch op {
		case OpImages:
			_, err = p.Images(context.Background(), ImageSearchParams{Query: "q", Language: "  "})
		case OpNews:
			_, err = p.News(context.Background(), NewsSearchParams{Query: "q", Language: "  "})
		default:
			_, err = p.Web(context.Background(), WebSearchParams{Query: "q", Language: "  "})
		}
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		q := f.last(t).URL.Query()
		for _, k := range []string{"lang", "region"} {
			if _, ok := q[k]; ok {
				t.Errorf("%s: %s must not be sent", op, k)
			}
		}
	}
}

func TestDegoogTime(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "", "any": "", "custom": "", "decade": "", "hour": "hour", "day": "day", "week": "week", "month": "month", "year": "year"} {
		if got := degoogTime(in); got != want {
			t.Errorf("degoogTime(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDegoogProvider_BearerHeader(t *testing.T) {
	t.Parallel()
	f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("e", 1)})))
	p := newTestDegoog(ts.URL, "k-1")
	for _, op := range degoogOps {
		if _, err := degoogRun(context.Background(), p, op, 3); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if got := f.last(t).Header.Get("Authorization"); got != "Bearer k-1" {
			t.Errorf("%s: Authorization = %q", op, got)
		}
		if strings.Contains(f.last(t).URL.RawQuery, "k-1") {
			t.Errorf("%s: key leaked into the query string", op)
		}
	}
}

func TestDegoogProvider_BaseURLPath(t *testing.T) {
	t.Parallel()
	f, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("e", 1)})))
	for base, path := range map[string]string{ts.URL + "/": "/api/search", ts.URL + "/degoog/": "/degoog/api/search"} {
		if _, err := newTestDegoog(base, "").Web(context.Background(), WebSearchParams{Query: "q"}); err != nil {
			t.Fatal(err)
		}
		if got := f.last(t).URL.Path; got != path {
			t.Errorf("base %q requested %q, want %q", base, got, path)
		}
	}
}

func TestDegoogProvider_WebMapping(t *testing.T) {
	t.Parallel()
	noSnippet := degoogRow("B", "https://b.example/", "")
	noSnippet["content"] = "from content"
	dated := degoogRow("C", "https://c.example/", "s")
	dated["publishedAt"] = "2026-02-12"
	rows := []map[string]any{
		degoogRow("A", "https://a.example/", "sa"),
		degoogRow("skip-empty", "", "x"),
		degoogRow("skip-relative", "/local/path", "x"),
		degoogRow("skip-js", "javascript:alert(1)", "x"),
		noSnippet,
		dated,
	}
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(rows, []map[string]any{degoogTimingOK("bing", 6)})))
	got, err := newTestDegoog(ts.URL, "").Web(context.Background(), WebSearchParams{Query: "q", NumResults: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 results, got %d: %+v", len(got), got)
	}
	if got[0].Title != "A" || got[0].URL != "https://a.example/" || got[0].DisplayLink != "https://a.example/" || got[0].Snippet != "sa" {
		t.Errorf("row 0 = %+v", got[0])
	}
	if got[1].Title != "B" || got[1].Snippet != "from content" {
		t.Errorf("row 1 = %+v", got[1])
	}
	if got[2].PublishedAt != "2026-02-12T00:00:00Z" {
		t.Errorf("publishedAt = %q", got[2].PublishedAt)
	}
	if got[0].PublishedAt != "" {
		t.Errorf("empty publishedAt must stay empty, got %q", got[0].PublishedAt)
	}
}

func TestDegoogProvider_NumResultsCut(t *testing.T) {
	t.Parallel()
	var rows []map[string]any
	for i := 0; i < 250; i++ {
		r := degoogRow(fmt.Sprintf("r%d", i), fmt.Sprintf("https://e.example/%d", i), "s")
		r["imageUrl"] = degoogProxy(fmt.Sprintf("https://img.example/%d.png?w=1", i))
		rows = append(rows, r)
	}
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(rows, []map[string]any{degoogTimingOK("e", 250)})))
	p := newTestDegoog(ts.URL, "")
	for _, c := range []struct {
		op      Operation
		n, want int
	}{{OpWeb, 7, 7}, {OpWeb, 0, 10}, {OpWeb, 25, 25}, {OpNews, 50, 50}, {OpImages, 200, 200}} {
		n, err := degoogRun(context.Background(), p, c.op, c.n)
		if err != nil || n != c.want {
			t.Errorf("%s NumResults=%d: got %d results, err=%v; want %d", c.op, c.n, n, err, c.want)
		}
	}
	web, _ := p.Web(context.Background(), WebSearchParams{Query: "q", NumResults: 3})
	for i, r := range web {
		if r.Title != fmt.Sprintf("r%d", i) {
			t.Errorf("order not kept: index %d is %q", i, r.Title)
		}
	}
}

func TestDegoogProvider_NewsMapping(t *testing.T) {
	t.Parallel()
	a := degoogRow("Fed holds", "https://finance.example/fed", "snip")
	a["source"] = "Yahoo Finance"
	a["publishedAt"] = "2026-02-12"
	b := degoogRow("Other", "https://cnbc.example/x", "s2")
	b["source"] = "CNBC"
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{a, b}, []map[string]any{degoogTimingOK("ddg-news", 2)})))
	got, err := newTestDegoog(ts.URL, "").News(context.Background(), NewsSearchParams{Query: "fed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Source != "Yahoo Finance" || got[1].Source != "CNBC" {
		t.Fatalf("got %+v", got)
	}
	if got[0].PublishedAt != "2026-02-12T00:00:00Z" || got[1].PublishedAt != "" {
		t.Errorf("publishedAt = %q / %q", got[0].PublishedAt, got[1].PublishedAt)
	}
	if got[0].URL != "https://finance.example/fed" || got[0].Snippet != "snip" || got[0].Title != "Fed holds" {
		t.Errorf("row 0 = %+v", got[0])
	}
}

func TestDegoogImageURL(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{degoogProxy(degoogImgOrig), degoogImgOrig},
		{"/degoog" + degoogProxy(degoogImgOrig), degoogImgOrig},
		{"https://search.example" + degoogProxy(degoogThumbOrig), degoogThumbOrig},
		{"https://cdn.example/x.png?a=1&b=2", "https://cdn.example/x.png?a=1&b=2"},
		{degoogProxy("javascript:alert(1)"), ""},
		{degoogProxy("data:image/png;base64,AAAA"), ""},
		{degoogProxy("/rel.png"), ""},
		{degoogProxy("https:///nohost"), ""},
		{degoogProxy("ftp://h/x"), ""},
		{"/api/proxy/image?sig=abc", ""},
		{"/static/x.png", ""},
		{"", ""},
		{"%zz", ""},
	}
	for _, c := range cases {
		if got := degoogImageURL(c.in); got != c.want {
			t.Errorf("degoogImageURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDegoogProvider_ImageMapping(t *testing.T) {
	t.Parallel()
	good := degoogFixedRow()
	badThumb := degoogRow("bad thumb", "https://page.example/b", "s")
	badThumb["imageUrl"] = degoogProxy("https://img.example/b.jpg?x=1&y=2")
	badThumb["thumbnail"] = "/static/thumb.png"
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody([]map[string]any{good, badThumb}, []map[string]any{degoogTimingOK("ddg-images", 2)})))
	got, err := newTestDegoog(ts.URL, "").Images(context.Background(), ImageSearchParams{Query: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2, got %+v", got)
	}
	if got[0].Link != degoogImgOrig {
		t.Errorf("Link = %q, want %q", got[0].Link, degoogImgOrig)
	}
	if got[0].ThumbnailLink != degoogThumbOrig {
		t.Errorf("ThumbnailLink = %q, want %q", got[0].ThumbnailLink, degoogThumbOrig)
	}
	if got[0].DisplayLink != "https://page.example/a" || got[0].ContextLink != "https://page.example/a" || got[0].Title != "T" {
		t.Errorf("row 0 = %+v", got[0])
	}
	if got[1].Link != "https://img.example/b.jpg?x=1&y=2" || got[1].ThumbnailLink != "" {
		t.Errorf("row 1 = %+v", got[1])
	}
}

func TestDegoogProvider_ImageNeverEmitsProxyPath(t *testing.T) {
	t.Parallel()
	var rows []map[string]any
	for i, raw := range []string{"/static/a.png", degoogProxy("javascript:x"), "", degoogProxy("/rel")} {
		r := degoogRow(fmt.Sprintf("bad%d", i), "https://p.example/", "s")
		r["imageUrl"] = raw
		r["thumbnail"] = raw
		rows = append(rows, r)
	}
	for i := 0; i < 3; i++ {
		r := degoogRow(fmt.Sprintf("good%d", i), "https://p.example/", "s")
		r["imageUrl"] = degoogProxy(fmt.Sprintf("https://img.example/%d.png", i))
		r["thumbnail"] = "/api/proxy/image?sig=only"
		rows = append(rows, r)
	}
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(rows, []map[string]any{degoogTimingOK("e", 7)})))
	got, err := newTestDegoog(ts.URL, "").Images(context.Background(), ImageSearchParams{Query: "q", NumResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "good0" || got[1].Title != "good1" {
		t.Fatalf("skipped rows must not count toward NumResults; got %+v", got)
	}
	for _, r := range got {
		for _, v := range []string{r.Link, r.ThumbnailLink} {
			if strings.HasPrefix(v, "/") || strings.Contains(v, "/api/proxy/") {
				t.Errorf("instance-relative path emitted: %q", v)
			}
		}
	}
}

type degoogErrCase struct {
	name        string
	status      int
	body        string
	header      http.Header
	key         string
	want        string // substring; "" means success
	rateLimit   bool
	nonTripping bool
	// wantByOp overrides want for one operation; "" there means success.
	wantByOp map[Operation]string
	// notWant lists substrings the error must not contain.
	notWant []string
}

func TestDegoogProvider_ErrorMapping(t *testing.T) {
	t.Parallel()
	row := []map[string]any{degoogFixedRow()}
	relOnly := degoogRow("rel", "/x", "s")
	relOnly["imageUrl"] = "/static/x.png"
	noStatus := map[string]any{"name": "Abandoned", "id": "slow-engine", "time": 0, "resultCount": 0}
	cases := []degoogErrCase{
		{name: "401 without key", status: 401, body: `{"error":"You shall not pass!"}`, want: "HTTP 401, the instance refused the request; if it protects search routes, set DEGOOG_API_KEY (degoog also answers 401 when it cannot load its settings)"},
		{name: "401 with key", status: 401, key: "k", body: `{"error":"You shall not pass!"}`, want: "HTTP 401, the instance refused the request; check that DEGOOG_API_KEY matches the instance's search API key (degoog also answers 401 when it cannot load its settings)"},
		{name: "403 honeypot ban", status: 403, body: "<html>403</html>", want: "honeypot", notWant: []string{"401", "unauthorized"}},
		{name: "429", status: 429, body: `{"error":"Too many requests"}`, want: "rate limited (HTTP 429)", rateLimit: true},
		{name: "404", status: 404, body: "not found", want: "check that DEGOOG_URL is the instance base URL"},
		{name: "500", status: 500, body: "boom", want: "degoog: HTTP 500", notWant: []string{"boom"}},
		{name: "400", status: 400, body: degoogBody(row, nil), want: "degoog: HTTP 400"},
		{name: "418", status: 418, body: degoogBody(row, nil), want: "degoog: HTTP 418"},
		{name: "HTML body", status: 200, body: "<!doctype html><html></html>", want: "parse response, check that DEGOOG_URL"},
		{name: "no engine ran", status: 200, body: degoogBody(nil, nil), want: "no engine ran for type %s; install or enable", nonTripping: true},
		{name: "engineTimings missing", status: 200, body: `{"results":[]}`, want: "no engine ran for type %s", nonTripping: true},
		{name: "all rate limited", status: 200, body: degoogBody(nil, []map[string]any{degoogTimingFail("ddg", "rate_limited"), degoogTimingFail("brave-engine", "rate_limited")}),
			want: "no results for type %s; every engine is throttled (ddg=rate_limited, brave-engine=rate_limited). degoog caches this failure for about 2 minutes", nonTripping: true,
			// The tool layer turns these words into a generic "wait 60 seconds".
			notWant: []string{"rate limited", "429", "quota"}},
		{name: "all failed mixed", status: 200, body: degoogBody(nil, []map[string]any{degoogTimingFail("bing", "blocked"), degoogTimingFail("startpage", "captcha")}),
			want: "every engine failed (bing=blocked, startpage=captcha)", nonTripping: true, notWant: []string{"rate limited", "429", "403"}},
		{name: "ok with zero plus failure", status: 200, body: degoogBody(nil, []map[string]any{degoogTimingOK("wiki", 0), degoogTimingFail("bing", "timeout")}),
			want: "some engines failed (bing=timeout)", nonTripping: true, notWant: []string{"wiki"}},
		{name: "failure with unusable rows", status: 200, body: degoogBody([]map[string]any{relOnly}, []map[string]any{degoogTimingOK("e", 1), degoogTimingFail("f", "parse_error")}),
			want: "some engines failed (f=parse_error)", nonTripping: true},
		{name: "partial failure with results", status: 200, body: degoogBody(row, []map[string]any{degoogTimingOK("e", 1), degoogTimingFail("f", "rate_limited")})},
		{name: "all ok and empty", status: 200, body: degoogBody(nil, []map[string]any{degoogTimingOK("e", 0)}),
			wantByOp: map[Operation]string{OpImages: "no usable image results; every engine answered ok"}, nonTripping: true},
		{name: "status missing counts as ok", status: 200, body: degoogBody(nil, []map[string]any{noStatus}),
			wantByOp: map[Operation]string{OpImages: "no usable image results"}, nonTripping: true},
		{name: "results without timings are served", status: 200, body: `{"results":[` + mustJSON(degoogFixedRow()) + `]}`},
	}
	for _, c := range cases {
		for _, op := range degoogOps {
			t.Run(c.name+"/"+string(op), func(t *testing.T) {
				t.Parallel()
				_, ts := newDegoogFake(t, func(w http.ResponseWriter, _ *http.Request) {
					for k, v := range c.header {
						w.Header()[k] = v
					}
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.body))
				})
				want := c.want
				if v, ok := c.wantByOp[op]; ok {
					want = v
				}
				want = strings.ReplaceAll(want, "%s", degoogType(op))
				_, err := degoogRun(context.Background(), newTestDegoog(ts.URL, c.key), op, 5)
				if want == "" {
					if err != nil {
						t.Fatalf("want success, got %v", err)
					}
					return
				}
				if err == nil {
					t.Fatalf("want error containing %q, got nil", want)
				}
				msg := err.Error()
				if !strings.HasPrefix(msg, "degoog: ") || !strings.Contains(msg, want) {
					t.Errorf("error %q does not start with degoog: or lacks %q", msg, want)
				}
				if got := errors.Is(err, circuit.ErrRateLimit); got != c.rateLimit {
					t.Errorf("errors.Is(ErrRateLimit) = %v, want %v", got, c.rateLimit)
				}
				if got := errors.Is(err, circuit.ErrNonTripping); got != c.nonTripping {
					t.Errorf("errors.Is(ErrNonTripping) = %v, want %v", got, c.nonTripping)
				}
				if strings.Contains(msg, "non-tripping") {
					t.Errorf("sentinel text leaked: %q", msg)
				}
				for _, nw := range c.notWant {
					if strings.Contains(msg, nw) {
						t.Errorf("error %q must not contain %q", msg, nw)
					}
				}
			})
		}
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestDegoogProvider_NoEngineSafeHint(t *testing.T) {
	t.Parallel()
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(nil, nil)))
	p := newTestDegoog(ts.URL, "")
	_, err := p.Images(context.Background(), ImageSearchParams{Query: "q", Safe: "high"})
	if err == nil || !strings.Contains(err.Error(), "safe setting can also cause this") {
		t.Errorf("with safe sent, want the safe hint, got %v", err)
	}
	_, err = p.Images(context.Background(), ImageSearchParams{Query: "q"})
	if err == nil || strings.Contains(err.Error(), "safe setting") {
		t.Errorf("without safe, want no safe hint, got %v", err)
	}
}

func TestDegoogProvider_RetryAfter(t *testing.T) {
	t.Parallel()
	_, ts := newDegoogFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "with" {
			w.Header().Set("Retry-After", "120")
		}
		w.WriteHeader(429)
	})
	p := newTestDegoog(ts.URL, "")
	_, err := p.Web(context.Background(), WebSearchParams{Query: "with"})
	var rle *circuit.RateLimitError
	if !errors.As(err, &rle) || rle.After != 120*time.Second {
		t.Fatalf("want RateLimitError{After:120s}, got %v", err)
	}
	if !errors.Is(err, circuit.ErrRateLimit) {
		t.Error("RateLimitError must still match ErrRateLimit")
	}
	p = newTestDegoog(ts.URL, "")
	_, err = p.Web(context.Background(), WebSearchParams{Query: "without"})
	if errors.As(err, &rle) || !errors.Is(err, circuit.ErrRateLimit) {
		t.Errorf("without Retry-After want bare ErrRateLimit, got %v", err)
	}
}

// A 401 body, engine ids, names and errorReason all echo the key; none of it
// may reach the error text.
func TestDegoogProvider_ErrorsNeverContainKey(t *testing.T) {
	t.Parallel()
	const key = "sekrit-KEY-123"
	echo := func(status string) map[string]any {
		return map[string]any{"name": "name " + key, "id": key + "-engine", "status": status, "errorReason": "bad key " + key, "resultCount": 0}
	}
	bodies := []struct {
		status int
		body   string
	}{
		{401, `{"error":"You shall not pass! ` + key + `"}`},
		{403, "banned " + key},
		{429, key},
		{500, key},
		{200, "<html>" + key},
		{200, degoogBody(nil, []map[string]any{echo("rate_limited")})},
		{200, degoogBody(nil, []map[string]any{echo("blocked"), echo("captcha")})},
		{200, degoogBody(nil, []map[string]any{echo("ok"), echo("timeout")})},
		{200, degoogBody(nil, []map[string]any{echo(key)})},
		// Characters the filter drops must not rebuild the key, and a key
		// nested in another copy must not survive one removal pass.
		{200, degoogBody(nil, []map[string]any{{"id": "sekrit!-KEY-123", "status": "blocked"}, {"id": "sekrsekrit-KEY-123it-KEY-123", "status": "captcha"}})},
	}
	for _, b := range bodies {
		_, ts := newDegoogFake(t, jsonReply(b.status, b.body))
		for _, op := range degoogOps {
			_, err := degoogRun(context.Background(), newTestDegoog(ts.URL, key), op, 5)
			if err == nil {
				t.Fatalf("status %d %s: want error", b.status, op)
			}
			if strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "sekrit") {
				t.Errorf("status %d %s: key leaked: %q", b.status, op, err)
			}
		}
	}
}

func TestDegoogProvider_EngineTokensSanitized(t *testing.T) {
	t.Parallel()
	var timings []map[string]any
	timings = append(timings, map[string]any{"id": "evil\nengine; rm -rf /" + strings.Repeat("x", 80), "status": "blocked\r\n"})
	timings = append(timings, map[string]any{"name": "Only Name", "status": "captcha"})
	timings = append(timings, map[string]any{"status": "timeout"})
	// An id that sanitizes to nothing falls back to the name.
	timings = append(timings, map[string]any{"id": "引擎", "name": "Bing", "status": "blocked"})
	for i := 0; i < 9; i++ {
		timings = append(timings, degoogTimingFail(fmt.Sprintf("e%d", i), "network"))
	}
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(nil, timings)))
	_, err := newTestDegoog(ts.URL, "").Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil {
		t.Fatal("want error")
	}
	msg := err.Error()
	list := msg[strings.Index(msg, "(")+1 : strings.LastIndex(msg, ")")]
	for _, tok := range strings.Split(list, ", ") {
		if strings.ContainsAny(tok, "\n\r;/") || (strings.Contains(tok, " ") && !strings.HasPrefix(tok, "+")) {
			t.Errorf("unsafe characters kept in %q", tok)
		}
	}
	for _, want := range []string{"evilenginerm-rf", "=blocked", "OnlyName=captcha", "unknown=timeout", "Bing=blocked", "+5 more"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, strings.Repeat("x", 41)) {
		t.Errorf("token not cut: %q", msg)
	}
}

// The body is valid JSON larger than 5 MiB. Without the LimitReader it would
// parse and return a result, so this fails if the limit is removed.
func TestDegoogProvider_OversizeBody(t *testing.T) {
	t.Parallel()
	big := degoogRow("big", "https://big.example/", strings.Repeat("a", 6<<20))
	body := degoogBody([]map[string]any{big}, []map[string]any{degoogTimingOK("e", 1)})
	if !json.Valid([]byte(body)) || len(body) <= degoogMaxBody {
		t.Fatal("fixture must be valid JSON over the limit")
	}
	_, ts := newDegoogFake(t, jsonReply(200, body))
	res, err := newTestDegoog(ts.URL, "").Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.Contains(err.Error(), "degoog: parse response") {
		t.Fatalf("want parse error from the truncated body, got %v (%d results)", err, len(res))
	}
}

func TestDegoogProvider_ContextCanceled(t *testing.T) {
	t.Parallel()
	_, ts := newDegoogFake(t, jsonReply(200, degoogBody(nil, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newTestDegoog(ts.URL, "").Web(ctx, WebSearchParams{Query: "q"})
	if err == nil || !strings.HasPrefix(err.Error(), "degoog: request failed") || !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// The transport error must not carry the request URL: the query and host
// would reach LLM-facing text, and "401k ... quota" would match the tool
// layer's auth and rate-limit string checks.
func TestDegoogProvider_TransportErrorDropsURL(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.NotFoundHandler())
	base := ts.URL
	ts.Close()
	_, err := newTestDegoog(base, "").Web(context.Background(), WebSearchParams{Query: "401k rollover quota"})
	if err == nil {
		t.Fatal("want error")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "degoog: request failed: ") {
		t.Errorf("got %q", msg)
	}
	host := strings.TrimPrefix(base, "http://")
	for _, bad := range []string{"401", "quota", "rollover", "/api/search", "type=web", "rate limited", "unauthorized", host} {
		if strings.Contains(msg, bad) {
			t.Errorf("error %q contains %q", msg, bad)
		}
	}
	if errors.Is(err, circuit.ErrRateLimit) || errors.Is(err, circuit.ErrNonTripping) {
		t.Errorf("transport error must be a plain tripping failure: %v", err)
	}
}

// Every operation runs through the provider breaker. Without SEARCH_ROUTING it
// is the only protection against a failing instance.
func TestDegoogProvider_InstanceFailureTripsBreaker(t *testing.T) {
	t.Parallel()
	for _, op := range degoogOps {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()
			_, ts := newDegoogFake(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
			breaker := circuit.New(circuit.Config{FailureThreshold: 1, ResetTimeout: 60})
			p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: ts.Client(), Breaker: breaker})
			if _, err := degoogRun(context.Background(), p, op, 5); err == nil {
				t.Fatal("want HTTP 500 error")
			}
			if breaker.State() != circuit.StateOpen {
				t.Fatalf("HTTP 500 on %s must open a threshold-1 breaker, state %v", op, breaker.State())
			}
		})
	}
}

// Engine outcomes are per type, but one breaker serves all three operations.
// Image engine failures must never block web search, at the provider breaker
// or at the Router breaker.
func TestDegoogProvider_EngineErrorsDoNotTripBreaker(t *testing.T) {
	t.Parallel()
	_, ts := newDegoogFake(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "no-engine":
			jsonReply(200, degoogBody(nil, nil))(w, r)
		case "rate":
			jsonReply(200, degoogBody(nil, []map[string]any{degoogTimingFail("ddg-images", "rate_limited")}))(w, r)
		case "empty":
			jsonReply(200, degoogBody(nil, []map[string]any{degoogTimingOK("ddg-images", 0)}))(w, r)
		case "boom":
			w.WriteHeader(500)
		default:
			jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("bing", 1)}))(w, r)
		}
	})

	t.Run("provider breaker", func(t *testing.T) {
		t.Parallel()
		breaker := circuit.New(circuit.Config{FailureThreshold: 1, ResetTimeout: 60, Name: "degoog"})
		p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: ts.Client(), Breaker: breaker})
		for i := 0; i < 5; i++ {
			for _, q := range []string{"no-engine", "rate", "empty"} {
				if _, err := p.Images(context.Background(), ImageSearchParams{Query: q}); err == nil {
					t.Fatalf("%s: want engine error", q)
				}
			}
		}
		if breaker.State() != circuit.StateClosed {
			t.Fatalf("engine errors tripped the breaker: %v", breaker.State())
		}
		if res, err := p.Web(context.Background(), WebSearchParams{Query: "web"}); err != nil || len(res) != 1 {
			t.Fatalf("web must still be served: %d results, err=%v", len(res), err)
		}
		// Control: an instance failure does trip, so this test can fail.
		_, _ = p.Web(context.Background(), WebSearchParams{Query: "boom"})
		if breaker.State() != circuit.StateOpen {
			t.Fatal("control: HTTP 500 must trip a threshold-1 breaker")
		}
	})

	t.Run("router breaker", func(t *testing.T) {
		t.Parallel()
		p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: ts.Client(), Breaker: circuit.New(circuit.Config{FailureThreshold: 1, ResetTimeout: 60})})
		r := NewRouter(map[string]Provider{"degoog": p, "secondary": &successProvider{name: "secondary"}},
			RouterConfig{Routing: RoutingConfig{Default: []string{"degoog", "secondary"}}})
		for i := 0; i < 5; i++ {
			for _, q := range []string{"no-engine", "rate", "empty"} {
				ctx, trace := NewRoutingTrace(context.Background())
				if _, err := r.Images(ctx, ImageSearchParams{Query: q}); err != nil {
					t.Fatal(err)
				}
				if d := trace.Decision(); d.ProviderUsed != "secondary" || d.FallbackReason != FallbackReasonPrimaryUnavailable {
					t.Fatalf("%s: want fallback to secondary, got %+v", q, d)
				}
			}
		}
		ctx, trace := NewRoutingTrace(context.Background())
		if _, err := r.Web(ctx, WebSearchParams{Query: "web"}); err != nil {
			t.Fatal(err)
		}
		if d := trace.Decision(); d.ProviderUsed != "degoog" || d.Fallback {
			t.Fatalf("web must still be served by degoog, got %+v", d)
		}
	})
}

func degoogRouter(t *testing.T, reply func(http.ResponseWriter, *http.Request)) (*Router, *degoogFake) {
	t.Helper()
	f, ts := newDegoogFake(t, reply)
	p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: ts.Client(), Breaker: circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60})})
	r := NewRouter(map[string]Provider{"degoog": p, "secondary": &successProvider{name: "secondary"}},
		RouterConfig{Routing: RoutingConfig{Default: []string{"degoog", "secondary"}}})
	return r, f
}

func degoogRoute(t *testing.T, r *Router, op Operation) RoutingDecision {
	t.Helper()
	ctx, trace := NewRoutingTrace(context.Background())
	n, err := degoogRun(ctx, r, op, 5)
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	if n == 0 {
		t.Fatalf("%s: no results", op)
	}
	return trace.Decision()
}

func TestRouter_DegoogEngineFailuresFallBack(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{
		"no engines":     degoogBody(nil, nil),
		"all failed":     degoogBody(nil, []map[string]any{degoogTimingFail("bing", "blocked"), degoogTimingFail("startpage", "captcha")}),
		"all rate limit": degoogBody(nil, []map[string]any{degoogTimingFail("ddg", "rate_limited")}),
		"ok but failed":  degoogBody(nil, []map[string]any{degoogTimingOK("degoog-engine", 0), degoogTimingFail("bing", "blocked")}),
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := degoogRouter(t, jsonReply(200, body))
			for _, op := range degoogOps {
				d := degoogRoute(t, r, op)
				if d.ProviderUsed != "secondary" || !d.Fallback || d.FallbackReason != FallbackReasonPrimaryUnavailable ||
					len(d.Attempted) != 2 || d.Attempted[0] != "degoog" || d.Attempted[1] != "secondary" {
					t.Errorf("%s: decision %+v", op, d)
				}
			}
		})
	}
}

func TestRouter_DegoogImagesOkButEmptyFallsBack(t *testing.T) {
	t.Parallel()
	r, _ := degoogRouter(t, jsonReply(200, degoogBody(nil, []map[string]any{degoogTimingOK("ddg-images", 0)})))
	if d := degoogRoute(t, r, OpImages); d.ProviderUsed != "secondary" || !d.Fallback {
		t.Errorf("images: decision %+v", d)
	}
	// Web and news with every engine ok and no results are a real empty answer.
	for _, op := range []Operation{OpWeb, OpNews} {
		ctx, trace := NewRoutingTrace(context.Background())
		n, err := degoogRun(ctx, r, op, 5)
		if err != nil || n != 0 {
			t.Errorf("%s: want empty success, got %d, %v", op, n, err)
		}
		if d := trace.Decision(); d.ProviderUsed != "degoog" || d.Fallback {
			t.Errorf("%s: decision %+v", op, d)
		}
	}
}

func TestRouter_DegoogPartialFailureServes(t *testing.T) {
	t.Parallel()
	r, _ := degoogRouter(t, jsonReply(200, degoogBody([]map[string]any{degoogFixedRow()}, []map[string]any{degoogTimingOK("bing", 1), degoogTimingFail("brave-engine", "rate_limited")})))
	for _, op := range degoogOps {
		if d := degoogRoute(t, r, op); d.ProviderUsed != "degoog" || d.Fallback {
			t.Errorf("%s: decision %+v", op, d)
		}
	}
}

func TestRouter_DegoogInstanceDownFallsBack(t *testing.T) {
	t.Parallel()
	r, _ := degoogRouter(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	for _, op := range degoogOps {
		if d := degoogRoute(t, r, op); d.ProviderUsed != "secondary" || !d.Fallback {
			t.Errorf("%s: decision %+v", op, d)
		}
	}
}

type degoogRT func(*http.Request) (*http.Response, error)

func (f degoogRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDegoogTransportCauseHidesHost(t *testing.T) {
	t.Parallel()
	const host = "auth401-quota.internal"
	cert := &x509.Certificate{DNSNames: []string{"unauthorized.example"}}
	cases := map[string]struct {
		cause error
		want  string
	}{
		"dns":  {&net.DNSError{Err: "no such host", Name: host, IsNotFound: true}, "could not resolve the DEGOOG_URL host"},
		"dial": {&net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.9.8.7"), Port: 4444}, Err: errors.New("connect: connection refused")}, "connect: connection refused"},
		// The SSRF-safe dialer returns a plain error that names the host.
		"ssrf no IP":   {fmt.Errorf("no IP addresses found for %s", host), "no IP addresses found for the DEGOOG_URL host"},
		"cert verify":  {&tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: cert, Host: host}}, "TLS certificate check failed for the DEGOOG_URL host"},
		"hostname":     {x509.HostnameError{Certificate: cert, Host: host}, "TLS certificate check failed for the DEGOOG_URL host"},
		"ssrf blocked": {&net.OpError{Op: "dial", Net: "tcp", Err: scraper.ErrSSRFBlocked}, "SSRF protection blocked the DEGOOG_URL host; a localhost or private address needs its host listed in ALLOW_PRIVATE_HOSTS, and cloud metadata and *.svc.cluster.local hosts are always blocked"},
	}
	for name, c := range cases {
		client := &http.Client{Transport: degoogRT(func(*http.Request) (*http.Response, error) { return nil, c.cause })}
		p := NewDegoogProvider("https://"+host+":4444", "", Deps{HTTPClient: client, Breaker: circuit.New(circuit.Config{})})
		_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
		if err == nil {
			t.Fatalf("%s: want error", name)
		}
		msg := err.Error()
		if msg != "degoog: request failed: "+c.want {
			t.Errorf("%s: got %q, want cause %q", name, msg, c.want)
		}
		for _, bad := range []string{host, "10.9.8.7", "401", "quota", "unauthorized"} {
			if strings.Contains(msg, bad) {
				t.Errorf("%s: %q contains %q", name, msg, bad)
			}
		}
	}
}

// A real TLS handshake against a certificate for other names must not show
// the instance host or the certificate's names.
func TestDegoogProvider_TLSNameMismatchHidesHost(t *testing.T) {
	t.Parallel()
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)
	tr := ts.Client().Transport.(*http.Transport).Clone()
	addr := ts.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	_, port, _ := net.SplitHostPort(addr)
	p := NewDegoogProvider("https://degoog.internal.corp:"+port, "", Deps{HTTPClient: &http.Client{Transport: tr}, Breaker: circuit.New(circuit.Config{})})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil {
		t.Fatal("want TLS error")
	}
	if msg := err.Error(); msg != "degoog: request failed: TLS certificate check failed for the DEGOOG_URL host" {
		t.Errorf("got %q", msg)
	}
}

// The documented default (http://localhost:4444) without ALLOW_PRIVATE_IPS
// must say how to fix it, through the real SSRF-safe client.
func TestDegoogProvider_SSRFBlockedNamesFix(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)
	p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: scraper.NewSSRFSafeClient(false), Breaker: circuit.New(circuit.Config{})})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil {
		t.Fatal("want SSRF error")
	}
	msg := err.Error()
	for _, want := range []string{"DEGOOG_URL", "ALLOW_PRIVATE_HOSTS", "svc.cluster.local"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q does not name %q", msg, want)
		}
	}
	if strings.Contains(msg, "127.0.0.1") {
		t.Errorf("%q shows the instance address", msg)
	}
}

// A one-letter host must not be redacted inside other words.
func TestDegoogTransportCauseShortHost(t *testing.T) {
	t.Parallel()
	cause := errors.New("no IP addresses found for h; check the scheme")
	client := &http.Client{Transport: degoogRT(func(*http.Request) (*http.Response, error) { return nil, cause })}
	p := NewDegoogProvider("http://h:4444", "", Deps{HTTPClient: client, Breaker: circuit.New(circuit.Config{})})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	want := "degoog: request failed: no IP addresses found for the DEGOOG_URL host; check the scheme"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func TestRedactHost(t *testing.T) {
	t.Parallel()
	const r = "the DEGOOG_URL host"
	cases := []struct{ s, host, want string }{
		{"lookup h: no such host", "h", "lookup " + r + ": no such host"},
		{`unsupported protocol scheme "h"`, "h", `unsupported protocol scheme "` + r + `"`},
		{"dial degoog.lan:4444 and degoog.lan.", "degoog.lan", "dial " + r + ":4444 and " + r + "."},
		{"my-degoog.lan", "degoog.lan", "my-degoog.lan"},
		{"aaa", "aa", "aaa"},
		{"no host here", "", "no host here"},
		{"connect [::1]:4444", "::1", "connect [" + r + "]:4444"},
	}
	for _, c := range cases {
		if got := redactHost(c.s, c.host); got != c.want {
			t.Errorf("redactHost(%q, %q) = %q, want %q", c.s, c.host, got, c.want)
		}
	}
}

// In STDIO mode a bad DEGOOG_URL only logs a config error, so each request
// must fail with a message naming DEGOOG_URL, never reach the network, and
// never trip the breaker (an open breaker would hide the message).
func TestDegoogProvider_BadBaseURLNamesEnvVar(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "localhost:4444", "/rel", "ftp://h", "http://:4444", "http://user:pass@h"} {
		var calls atomic.Int32
		client := &http.Client{Transport: degoogRT(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, errors.New("must not be called")
		})}
		p := NewDegoogProvider(base, "", Deps{HTTPClient: client, Breaker: circuit.New(circuit.Config{FailureThreshold: 1, ResetTimeout: 60})})
		for _, op := range append(degoogOps, degoogOps...) {
			_, err := degoogRun(context.Background(), p, op, 3)
			if err == nil || !strings.Contains(err.Error(), "DEGOOG_URL is missing or not a valid base URL") {
				t.Fatalf("%q %s: got %v", base, op, err)
			}
			if !errors.Is(err, circuit.ErrNonTripping) {
				t.Errorf("%q %s: bad URL error must not trip the breaker: %v", base, op, err)
			}
			if strings.Contains(err.Error(), "user:pass") {
				t.Errorf("%q %s: error echoes the URL: %v", base, op, err)
			}
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("%q: transport called %d times", base, n)
		}
	}
}

// A connection reset while the body is read must not show the dialed
// address. The server sends headers and part of the body, then resets.
func TestDegoogProvider_BodyReadErrorHidesAddress(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n{\"results\":[")
		_ = buf.Flush()
		time.Sleep(50 * time.Millisecond)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		_ = conn.Close()
	}))
	t.Cleanup(ts.Close)
	_, port, _ := net.SplitHostPort(ts.Listener.Addr().String())
	p := NewDegoogProvider(ts.URL, "", Deps{HTTPClient: ts.Client(), Breaker: circuit.New(circuit.Config{})})
	_, err := p.Web(context.Background(), WebSearchParams{Query: "q"})
	if err == nil || !strings.HasPrefix(err.Error(), "degoog: read response: ") {
		t.Fatalf("want a read error, got %v", err)
	}
	for _, bad := range []string{"127.0.0.1", ":" + port, "tcp "} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("%q shows the address (%q)", err.Error(), bad)
		}
	}
}
