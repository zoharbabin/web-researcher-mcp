//go:build live

package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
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
	n, timings := degoogRawFetch(t, base, query, typ)
	t.Logf("raw %s: %d results, engines %+v", typ, n, timings)
	return n
}

func degoogRawFetch(t *testing.T, base, query, typ string) (int, []degoogTiming) {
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
	return len(raw.Results), raw.EngineTimings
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

type degoogEvalCase struct {
	typ   string
	query string
}

// degoogEvalCases is the fixed labeled set: varied domains per type.
var degoogEvalCases = []degoogEvalCase{
	{"web", "golang context package cancellation"},
	{"web", "rust borrow checker explained"},
	{"web", "python asyncio event loop tutorial"},
	{"web", "mitochondria function in the cell"},
	{"web", "how does the federal reserve set interest rates"},
	{"web", "kubernetes pod disruption budget"},
	{"web", "history of the Roman aqueducts"},
	{"web", "best way to season a cast iron skillet"},
	{"web", "GDPR right to erasure article 17"},
	{"images", "golden gate bridge sunset"},
	{"images", "red panda"},
	{"images", "mount fuji autumn"},
	{"news", "federal reserve interest rates"},
	{"news", "nasa artemis mission"},
	{"news", "european union climate policy"},
}

// evalDegoogCase runs one case and returns "" on pass, or the failure reason.
// Every URL field must be absolute http(s) and never an instance proxy path.
func evalDegoogCase(ctx context.Context, p *DegoogProvider, c degoogEvalCase) (n int, fail string) {
	var bad []string
	chk := func(field, v string, required bool) {
		switch {
		case v == "" && required:
			bad = append(bad, field+" empty")
		case v == "":
		case absHTTPURL(v) == "":
			bad = append(bad, field+" not absolute: "+v)
		case strings.Contains(v, "/api/proxy/"):
			bad = append(bad, field+" is a proxy path: "+v)
		}
	}
	switch c.typ {
	case "web":
		res, err := p.Web(ctx, WebSearchParams{Query: c.query, NumResults: 5})
		if err != nil {
			return 0, "error: " + err.Error()
		}
		n = len(res)
		for _, r := range res {
			chk("URL", r.URL, true)
		}
	case "images":
		res, err := p.Images(ctx, ImageSearchParams{Query: c.query, NumResults: 5})
		if err != nil {
			return 0, "error: " + err.Error()
		}
		n = len(res)
		for _, r := range res {
			chk("Link", r.Link, true)
			chk("ThumbnailLink", r.ThumbnailLink, true)
		}
	case "news":
		res, err := p.News(ctx, NewsSearchParams{Query: c.query, NumResults: 5})
		if err != nil {
			return 0, "error: " + err.Error()
		}
		n = len(res)
		for _, r := range res {
			chk("URL", r.URL, true)
			if r.Source == "" {
				bad = append(bad, "Source empty for "+r.URL)
			}
		}
	}
	if n == 0 {
		return 0, "no results"
	}
	if len(bad) > 0 {
		return n, strings.Join(bad, "; ")
	}
	return n, ""
}

func TestDegoogProviderLiveEval(t *testing.T) {
	base := os.Getenv("DEGOOG_URL")
	if base == "" {
		t.Skip("DEGOOG_URL not set")
	}
	p := degoogLiveProvider(base)
	ctx := context.Background()

	var table strings.Builder
	table.WriteString("\n| # | type | query | raw | mapped | verdict |\n|---|---|---|---|---|---|\n")
	passed, failed, upstream := 0, 0, 0
	for i, c := range degoogEvalCases {
		raw, timings := degoogRawFetch(t, base, c.query, c.typ)
		n, fail := evalDegoogCase(ctx, p, c)
		verdict := "PASS"
		switch {
		case fail == "":
			passed++
		case raw == 0 && n == 0 && strings.HasPrefix(fail, "error: degoog: "):
			// The instance itself returned nothing (for example its only image
			// engine was blocked) and the provider reported that as an error,
			// as designed. This is upstream availability, not a mapping fault.
			upstream++
			verdict = fmt.Sprintf("UPSTREAM (instance returned 0 rows, engines %+v)", timings)
		default:
			failed++
			verdict = "FAIL: " + fail
		}
		table.WriteString("| " + strconv.Itoa(i+1) + " | " + c.typ + " | " + c.query + " | " + strconv.Itoa(raw) + " | " + strconv.Itoa(n) + " | " + verdict + " |\n")
		time.Sleep(500 * time.Millisecond) // stay under upstream engine rate limits
	}
	evaluated := passed + failed
	t.Logf("%s\npass %d, fail %d, upstream-empty %d of %d. Pass rate over evaluated cases: %d/%d", table.String(), passed, failed, upstream, len(degoogEvalCases), passed, evaluated)
	// Upstream-empty cases are reported but not scored. Require enough scored
	// cases that the threshold means something.
	if evaluated < len(degoogEvalCases)*4/5 {
		t.Errorf("only %d of %d cases were scorable (instance returned nothing for the rest)", evaluated, len(degoogEvalCases))
	}
	if evaluated > 0 && float64(passed)/float64(evaluated) < 0.90 {
		t.Errorf("pass rate %d/%d is below the 90%% threshold", passed, evaluated)
	}
}

// TestDegoogProviderLiveAuth needs an instance with search API-key protection
// on. The instance may have no engines: a request that passes auth then ends
// in the no-engine error instead of a 401.
//
//	DEGOOG_AUTH_URL=http://127.0.0.1:4446 DEGOOG_AUTH_KEY=<64 hex> go test -tags=live -run LiveAuth ./internal/search/
func TestDegoogProviderLiveAuth(t *testing.T) {
	base, key := os.Getenv("DEGOOG_AUTH_URL"), os.Getenv("DEGOOG_AUTH_KEY")
	if base == "" || key == "" {
		t.Skip("DEGOOG_AUTH_URL and DEGOOG_AUTH_KEY not set")
	}
	deps := Deps{HTTPClient: degoogLiveClient(), Breaker: circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60})}
	wrong := strings.Repeat("a", len(key))
	cases := []struct {
		name, key, want string
	}{
		{"no key", "", "if it protects search routes, set DEGOOG_API_KEY"},
		{"wrong key", wrong, "check that DEGOOG_API_KEY matches"},
		{"right key", key, "no engine ran for type web"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := NewDegoogProvider(base, c.key, deps)
			_, err := p.Web(context.Background(), WebSearchParams{Query: "q", NumResults: 3})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
			for _, secret := range []string{key, wrong} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error leaks a key: %v", err)
				}
			}
			t.Logf("%s: %v", c.name, err)
		})
	}
}
