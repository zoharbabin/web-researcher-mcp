//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Issue #899: the degoog provider, end to end through the real binary over
// STDIO. Fakes stand in for degoog and SearXNG so the tests are deterministic.
// TestDegoog899_LiveInstances_E2E also runs against real local instances when
// DEGOOG_LIVE_URL (with engines) and DEGOOG_LIVE_EMPTY_URL (no engines) are set.

const degoog899Img = "https://tse2.mm.bing.net/th/id/OIP.2UGV_0os6dbsWU2AQwtREQHaEJ?r=0&pid=Api"

type degoog899Fake struct {
	mu    sync.Mutex
	auths []string
	paths []string
	types []string
}

// newDegoog899Fake serves the live /api/search shape. With engines=false it
// answers like an instance with nothing installed. wantKey, when set, makes
// every other key a 401.
func newDegoog899Fake(t *testing.T, engines bool, wantKey string) (*degoog899Fake, string) {
	t.Helper()
	f := &degoog899Fake{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		typ := r.URL.Query().Get("type")
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		f.types = append(f.types, typ)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if wantKey != "" && r.Header.Get("Authorization") != "Bearer "+wantKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"You shall not pass!"}`))
			return
		}
		body := map[string]any{"results": []any{}, "engineTimings": []any{}, "query": r.URL.Query().Get("q"), "type": typ}
		if engines {
			row := map[string]any{
				"title": "degoog " + typ + " hit", "url": "https://degoog-fake.example/" + typ,
				"snippet": "from the fake degoog", "source": "Fake Publisher", "score": 10,
				"sources": []string{"Bing"}, "publishedAt": "2026-02-12",
			}
			if typ == "images" {
				row["imageUrl"] = "/api/proxy/image?url=" + url.QueryEscape(degoog899Img) + "&sig=abc"
				row["thumbnail"] = "/api/proxy/image?url=" + url.QueryEscape(degoog899Img) + "&sig=def"
			}
			body["results"] = []any{row}
			body["engineTimings"] = []any{map[string]any{"name": "Bing", "id": "bing-engine", "time": 200, "resultCount": 1, "status": "ok"}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	return f, ts.URL
}

// newSearXNG899Fake serves SearXNG's JSON for general, images and news.
func newSearXNG899Fake(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cat := r.URL.Query().Get("categories")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{map[string]any{
			"title": "searxng " + cat + " hit", "url": "https://searxng-fake.example/" + cat,
			"content": "from the fake searxng", "engine": "bing",
			"img_src": "https://searxng-fake.example/img.png", "thumbnail_src": "https://searxng-fake.example/t.png",
		}}})
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// degoog899Env pins every variable these tests depend on, so the developer's
// shell cannot leak in (later entries win in os/exec).
func degoog899Env(t *testing.T, extra ...string) []string {
	t.Helper()
	env := []string{
		"ALLOW_PRIVATE_IPS=true",
		"CHROME_PATH=disabled",
		"JINA_READER_DISABLED=true",
		"CACHE_DIR=" + t.TempDir(),
		"SEARCH_ROUTING=",
		"SEARCH_PROVIDER=duckduckgo",
		"DEGOOG_URL=",
		"DEGOOG_API_KEY=",
		"SEARXNG_URL=",
		"SEARXNG_BASIC_AUTH=",
		"SEARXNG_HEADERS=",
	}
	return append(env, extra...)
}

type degoog899Result struct {
	IsError bool `json:"isError"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	Meta struct {
		Routing struct {
			ProviderUsed string   `json:"provider_used"`
			Attempted    []string `json:"providers_attempted"`
			Fallback     bool     `json:"fallback"`
		} `json:"routing"`
	} `json:"_meta"`
}

func degoog899Call(t *testing.T, h *providerHarness, tool string, args map[string]any) (degoog899Result, map[string]any) {
	t.Helper()
	raw := h.callTool(t, tool, args)
	var r degoog899Result
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("%s: parse result: %v\nraw: %s", tool, err, raw)
	}
	if len(r.Content) == 0 {
		t.Fatalf("%s: empty content: %s", tool, raw)
	}
	var body map[string]any
	if !r.IsError {
		if err := json.Unmarshal([]byte(r.Content[0].Text), &body); err != nil {
			t.Fatalf("%s: content is not JSON: %v\n%s", tool, err, r.Content[0].Text)
		}
	}
	return r, body
}

// firstField returns field of the first entry in list key.
func firstField(t *testing.T, body map[string]any, key, field string) string {
	t.Helper()
	list, _ := body[key].([]any)
	if len(list) == 0 {
		t.Fatalf("no %s in %v", key, body)
	}
	m, _ := list[0].(map[string]any)
	s, _ := m[field].(string)
	return s
}

func TestDegoog899_DirectProvider_E2E(t *testing.T) {
	f, base := newDegoog899Fake(t, true, "e2e-key")
	h := newProviderHarness(t, degoog899Env(t, "SEARCH_PROVIDER=degoog", "DEGOOG_URL="+base, "DEGOOG_API_KEY=e2e-key"))
	defer h.shutdown()
	h.initialize(t)

	r, body := degoog899Call(t, h, "web_search", map[string]any{"query": "degoog899 direct web", "num_results": 3})
	if r.IsError {
		t.Fatalf("web_search error: %s", r.Content[0].Text)
	}
	if got := firstField(t, body, "results", "url"); got != "https://degoog-fake.example/web" {
		t.Errorf("web url = %q", got)
	}
	if got := firstField(t, body, "results", "publishedAt"); got != "2026-02-12T00:00:00Z" {
		t.Errorf("web publishedAt = %q", got)
	}

	r, body = degoog899Call(t, h, "image_search", map[string]any{"query": "degoog899 direct images", "num_results": 3})
	if r.IsError {
		t.Fatalf("image_search error: %s", r.Content[0].Text)
	}
	if got := firstField(t, body, "images", "link"); got != degoog899Img {
		t.Errorf("image link = %q, want %q", got, degoog899Img)
	}
	if strings.Contains(r.Content[0].Text, "/api/proxy/") {
		t.Error("image_search returned an instance proxy path")
	}

	r, body = degoog899Call(t, h, "news_search", map[string]any{"query": "degoog899 direct news", "num_results": 3, "time_range": "hour"})
	if r.IsError {
		t.Fatalf("news_search error: %s", r.Content[0].Text)
	}
	if got := firstField(t, body, "articles", "source"); got != "Fake Publisher" {
		t.Errorf("news source = %q", got)
	}
	if w, _ := body["warning"].(string); !strings.Contains(w, "degoog") {
		t.Errorf("news hour warning missing: %q", w)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.types) != 3 {
		t.Fatalf("fake saw %d requests, want 3: %v", len(f.types), f.types)
	}
	for i := range f.types {
		if f.auths[i] != "Bearer e2e-key" || f.paths[i] != "/api/search" {
			t.Errorf("request %d: auth %q path %q", i, f.auths[i], f.paths[i])
		}
	}
	if strings.Join(f.types, ",") != "web,images,news" {
		t.Errorf("types = %v", f.types)
	}
}

func TestDegoog899_ExplicitProviderParam_E2E(t *testing.T) {
	_, base := newDegoog899Fake(t, true, "")
	h := newProviderHarness(t, degoog899Env(t, "DEGOOG_URL="+base))
	defer h.shutdown()
	h.initialize(t)

	r, body := degoog899Call(t, h, "web_search", map[string]any{"query": "degoog899 explicit", "provider": "degoog"})
	if r.IsError {
		t.Fatalf("web_search error: %s", r.Content[0].Text)
	}
	if got := firstField(t, body, "results", "url"); got != "https://degoog-fake.example/web" {
		t.Errorf("url = %q", got)
	}
}

func TestDegoog899_AuthError_E2E(t *testing.T) {
	_, base := newDegoog899Fake(t, true, "right-key")
	h := newProviderHarness(t, degoog899Env(t, "SEARCH_PROVIDER=degoog", "DEGOOG_URL="+base, "DEGOOG_API_KEY=wrong-key-e2e"))
	defer h.shutdown()
	h.initialize(t)

	r, _ := degoog899Call(t, h, "web_search", map[string]any{"query": "degoog899 auth"})
	text := r.Content[0].Text
	t.Logf("auth error text: %s", text)
	if !r.IsError || !strings.Contains(text, "DEGOOG_API_KEY") {
		t.Fatalf("want an auth error naming DEGOOG_API_KEY, got isError=%v %s", r.IsError, text)
	}
	if strings.Contains(text, "wrong-key-e2e") {
		t.Errorf("key leaked: %s", text)
	}
}

func TestDegoog899_NoEngineError_E2E(t *testing.T) {
	_, base := newDegoog899Fake(t, false, "")
	h := newProviderHarness(t, degoog899Env(t, "SEARCH_PROVIDER=degoog", "DEGOOG_URL="+base))
	defer h.shutdown()
	h.initialize(t)

	r, _ := degoog899Call(t, h, "web_search", map[string]any{"query": "degoog899 no engine"})
	t.Logf("no-engine error text: %s", r.Content[0].Text)
	if !r.IsError || !strings.Contains(r.Content[0].Text, "no engine ran for type web") {
		t.Fatalf("want no-engine error, got isError=%v %s", r.IsError, r.Content[0].Text)
	}
}

func degoog899AssertFallback(t *testing.T, h *providerHarness, wantUsed string) {
	t.Helper()
	for _, c := range []struct{ tool, key, field string }{
		{"web_search", "results", "url"},
		{"image_search", "images", "link"},
		{"news_search", "articles", "url"},
	} {
		r, body := degoog899Call(t, h, c.tool, map[string]any{"query": "degoog899 fallback " + c.tool, "num_results": 3})
		if r.IsError {
			t.Fatalf("%s error: %s", c.tool, r.Content[0].Text)
		}
		rt := r.Meta.Routing
		if rt.ProviderUsed != wantUsed || !rt.Fallback || len(rt.Attempted) != 2 || rt.Attempted[0] != "degoog" || rt.Attempted[1] != wantUsed {
			t.Errorf("%s: routing %+v", c.tool, rt)
		}
		if got := firstField(t, body, c.key, c.field); !strings.Contains(got, "searxng-fake.example") {
			t.Errorf("%s: %s = %q, want the fake SearXNG", c.tool, c.field, got)
		}
	}
}

func TestDegoog899_RoutingFallback_E2E(t *testing.T) {
	_, base := newDegoog899Fake(t, false, "")
	searx := newSearXNG899Fake(t)
	h := newProviderHarness(t, degoog899Env(t, "DEGOOG_URL="+base, "SEARXNG_URL="+searx, "SEARCH_ROUTING=degoog,searxng"))
	defer h.shutdown()
	h.initialize(t)
	degoog899AssertFallback(t, h, "searxng")
}

// newDegoog899BlockedFake answers like an instance whose every engine failed.
func newDegoog899BlockedFake(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}, "engineTimings": []any{
			map[string]any{"name": "Bing", "id": "bing-engine", "time": 90, "resultCount": 0, "status": "blocked"},
			map[string]any{"name": "Startpage", "id": "startpage-engine", "time": 80, "resultCount": 0, "status": "captcha"},
		}})
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestDegoog899_AllEnginesBlockedFallsBack_E2E(t *testing.T) {
	base := newDegoog899BlockedFake(t)
	searx := newSearXNG899Fake(t)
	h := newProviderHarness(t, degoog899Env(t, "DEGOOG_URL="+base, "SEARXNG_URL="+searx, "SEARCH_ROUTING=degoog,searxng"))
	defer h.shutdown()
	h.initialize(t)
	degoog899AssertFallback(t, h, "searxng")
}

func TestDegoog899_AllEnginesBlockedDirectError_E2E(t *testing.T) {
	base := newDegoog899BlockedFake(t)
	h := newProviderHarness(t, degoog899Env(t, "SEARCH_PROVIDER=degoog", "DEGOOG_URL="+base))
	defer h.shutdown()
	h.initialize(t)

	r, _ := degoog899Call(t, h, "web_search", map[string]any{"query": "degoog899 blocked direct"})
	text := r.Content[0].Text
	t.Logf("blocked error text: %s", text)
	if !r.IsError || !strings.Contains(text, "every engine failed") || !strings.Contains(text, "bing-engine=blocked") {
		t.Fatalf("want an every-engine-failed error naming the engines, got isError=%v %s", r.IsError, text)
	}
}

// A wrong key in routed mode falls back to the next provider, and the key
// never reaches the result or the routing metadata.
func TestDegoog899_AuthErrorRoutedFallsBack_E2E(t *testing.T) {
	f, base := newDegoog899Fake(t, true, "right-key")
	searx := newSearXNG899Fake(t)
	const wrong = "wrong-key-routed-e2e"
	h := newProviderHarness(t, degoog899Env(t, "DEGOOG_URL="+base, "DEGOOG_API_KEY="+wrong, "SEARXNG_URL="+searx, "SEARCH_ROUTING=degoog,searxng"))
	defer h.shutdown()
	h.initialize(t)

	raw := h.callTool(t, "web_search", map[string]any{"query": "degoog899 auth routed", "num_results": 3})
	if strings.Contains(string(raw), wrong) {
		t.Errorf("key leaked in the tool result: %s", raw)
	}
	var r degoog899Result
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if r.IsError || r.Meta.Routing.ProviderUsed != "searxng" || !r.Meta.Routing.Fallback {
		t.Errorf("want fallback to searxng, got isError=%v routing=%+v", r.IsError, r.Meta.Routing)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auths) == 0 || f.auths[0] != "Bearer "+wrong {
		t.Errorf("degoog was not tried first with the Bearer key: %v", f.auths)
	}
}

// degoog899RawCount asks the instance directly for the same query, so a live
// subtest skips only when degoog itself had nothing, never when our mapping
// dropped every row.
func degoog899RawCount(t *testing.T, base, query, typ, safeMode string) int {
	t.Helper()
	q := url.Values{"q": {query}, "type": {typ}}
	if safeMode != "" {
		q.Set("safeMode", safeMode)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(base, "/")+"/api/search?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("raw %s request: %v", typ, err)
	}
	defer resp.Body.Close()
	var raw struct {
		Results []json.RawMessage `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("raw %s decode (HTTP %d): %v", typ, resp.StatusCode, err)
	}
	return len(raw.Results)
}

func degoog899AbsHTTP(t *testing.T, field, v string) {
	t.Helper()
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		t.Errorf("%s %q is not an absolute http(s) URL: %v", field, v, err)
	}
}

// Runs only when real local instances are given. The fallback target is a
// local fake SearXNG, so the result never depends on a public engine.
func TestDegoog899_LiveInstances_E2E(t *testing.T) {
	live, empty := os.Getenv("DEGOOG_LIVE_URL"), os.Getenv("DEGOOG_LIVE_EMPTY_URL")
	if live == "" || empty == "" {
		t.Skip("DEGOOG_LIVE_URL and DEGOOG_LIVE_EMPTY_URL not set")
	}

	t.Run("served by degoog", func(t *testing.T) {
		h := newProviderHarness(t, degoog899Env(t, "SEARCH_PROVIDER=degoog", "DEGOOG_URL="+live))
		defer h.shutdown()
		h.initialize(t)
		t.Run("web", func(t *testing.T) {
			const query = "golang context package"
			if degoog899RawCount(t, live, query, "web", "") == 0 {
				t.Skip("the instance returned no raw web rows (upstream engines blocked)")
			}
			r, body := degoog899Call(t, h, "web_search", map[string]any{"query": query, "num_results": 5})
			if r.IsError {
				t.Fatalf("web_search error: %s", r.Content[0].Text)
			}
			degoog899AbsHTTP(t, "first url", firstField(t, body, "results", "url"))
		})
		t.Run("images", func(t *testing.T) {
			const query = "red panda"
			// DuckDuckGo Images can answer ok with 0 rows for one safe setting
			// and serve another, so try each (tool value, degoog value).
			args := map[string]any{"query": query, "num_results": 5}
			served := false
			for _, s := range [][2]string{{"", ""}, {"off", "off"}, {"medium", "moderate"}} {
				if degoog899RawCount(t, live, query, "images", s[1]) > 0 {
					if s[0] != "" {
						args["safe"] = s[0]
					}
					served = true
					break
				}
			}
			if !served {
				t.Skip("the instance returned no raw image rows for any safe setting")
			}
			r, body := degoog899Call(t, h, "image_search", args)
			if r.IsError {
				t.Fatalf("image_search error: %s", r.Content[0].Text)
			}
			degoog899AbsHTTP(t, "first image link", firstField(t, body, "images", "link"))
			if strings.Contains(r.Content[0].Text, "/api/proxy/") {
				t.Errorf("image_search returned an instance proxy path: %s", r.Content[0].Text)
			}
		})
		t.Run("news", func(t *testing.T) {
			const query = "federal reserve interest rates"
			if degoog899RawCount(t, live, query, "news", "") == 0 {
				t.Skip("the instance returned no raw news rows (upstream engines blocked)")
			}
			r, body := degoog899Call(t, h, "news_search", map[string]any{"query": query, "num_results": 5})
			if r.IsError {
				t.Fatalf("news_search error: %s", r.Content[0].Text)
			}
			degoog899AbsHTTP(t, "first article url", firstField(t, body, "articles", "url"))
			if src := firstField(t, body, "articles", "source"); src == "" {
				t.Error("first article has no source")
			}
		})
	})

	t.Run("empty instance falls back", func(t *testing.T) {
		searx := newSearXNG899Fake(t)
		h := newProviderHarness(t, degoog899Env(t, "DEGOOG_URL="+empty, "SEARXNG_URL="+searx, "SEARCH_ROUTING=degoog,searxng"))
		defer h.shutdown()
		h.initialize(t)
		degoog899AssertFallback(t, h, "searxng")
	})
}
