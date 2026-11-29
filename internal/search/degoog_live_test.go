//go:build live

package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// degoogEvalAbs returns v when it is an absolute http(s) URL with a host. It
// does not call the provider's absHTTPURL, so a bug there cannot move the
// expected value and the mapped value together.
func degoogEvalAbs(v string) string {
	v = strings.TrimSpace(v)
	low := strings.ToLower(v)
	rest, ok := strings.CutPrefix(low, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(low, "http://")
	}
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" {
		return ""
	}
	return v
}

func degoogAbsHTTP(t *testing.T, field, v string) {
	t.Helper()
	if degoogEvalAbs(v) == "" {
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
	{"images", "eiffel tower at night"},
	{"images", "golden retriever puppy"},
	{"images", "aurora borealis iceland"},
	{"news", "federal reserve interest rates"},
	{"news", "nasa artemis mission"},
	{"news", "european union climate policy"},
}

// degoogEvalMinPerType is the fewest scored cases each type needs, so a type
// that the instance never served cannot hide behind the other two.
const degoogEvalMinPerType = 2

// degoogEvalMinAvailability is the share of cases per type (scored /
// (scored + upstream-empty)) below which the eval logs a warning. It does not
// fail the eval: an upstream-empty case means the instance itself returned no
// rows, even for the plain q and type request the eval tries first, so it
// measures the engines, not this code. degoog caches such an ok-but-empty answer for up to 12 hours, so a
// failing gate here would stay red with no code change. Mapping is held to
// 100% on every scored case, and degoogEvalMinPerType still needs each type
// to be exercised.
const degoogEvalMinAvailability = 0.90

// degoogEvalSafes are the image safe settings tried in order. DuckDuckGo
// Images has answered ok with 0 rows for one setting and served another.
var degoogEvalSafes = []string{"", "off", "medium"}

// degoogCapture keeps the last raw reply body the provider received, so the
// eval compares the mapped output with the exact reply it came from. The eval
// runs cases one at a time, so no lock is needed.
type degoogCapture struct {
	base http.RoundTripper
	body []byte
}

func (c *degoogCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.body = nil
	resp, err := c.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	c.body = b
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

// degoogFidelity counts, per field, how many mapped values equal the value
// expected from the raw reply.
type degoogFidelity map[string]*[2]int // field -> {match, total}

func (f degoogFidelity) check(bad *[]string, field string, i int, got, want string) {
	c := f[field]
	if c == nil {
		c = &[2]int{}
		f[field] = c
	}
	c[1]++
	if got == want {
		c[0]++
		return
	}
	*bad = append(*bad, fmt.Sprintf("%s[%d] = %q, want %q", field, i, degoogCut(got), degoogCut(want)))
}

func (f degoogFidelity) String() string {
	var parts []string
	for _, k := range []string{"count", "URL", "Title", "Snippet", "Source", "Link", "ThumbnailLink"} {
		if c := f[k]; c != nil {
			parts = append(parts, fmt.Sprintf("%s %d/%d", k, c[0], c[1]))
		}
	}
	return strings.Join(parts, ", ")
}

func degoogCut(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}

// degoogRawRows decodes the raw reply without the provider's own structs, so
// a wrong JSON tag in the provider cannot hide on both sides.
func degoogRawRows(body []byte) (rows []map[string]any, timings []map[string]any, err error) {
	var raw struct {
		Results       []map[string]any `json:"results"`
		EngineTimings []map[string]any `json:"engineTimings"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, err
	}
	return raw.Results, raw.EngineTimings, nil
}

func degoogStr(row map[string]any, k string) string {
	s, _ := row[k].(string)
	return s
}

// degoogWantImage is the original URL behind a raw imageUrl or thumbnail: the
// url= value of a /api/proxy/image path, or the value itself when absolute.
// It is written apart from the provider's degoogImageURL on purpose.
func degoogWantImage(v string) string {
	v = strings.TrimSpace(v)
	if path, query, ok := strings.Cut(v, "?"); ok && strings.HasSuffix(path, "/api/proxy/image") {
		vals, _ := url.ParseQuery(query)
		return degoogEvalAbs(vals.Get("url"))
	}
	return degoogEvalAbs(v)
}

// degoogEvalRequired lists the fields that must be non-empty per type.
var degoogEvalRequired = map[string]map[string]bool{
	"web":    {"URL": true, "Title": true},
	"images": {"Link": true},
	"news":   {"URL": true, "Title": true, "Source": true},
}

type degoogEvalResult struct {
	raw, mapped int
	err         error
	bad         []string
	timings     []map[string]any
}

// evalDegoogCase runs one case and compares the mapped output, field by field
// and in order, with the raw reply the provider received. Rows the provider
// must drop (no absolute http(s) URL) are dropped from the expected list too.
func evalDegoogCase(ctx context.Context, p *DegoogProvider, capt *degoogCapture, fid degoogFidelity, c degoogEvalCase, safe string) degoogEvalResult {
	const limit = 5
	var res degoogEvalResult
	var mapped [][]string // per row: the compared field values, in fields order
	var fields []string
	switch c.typ {
	case "web":
		fields = []string{"URL", "Title", "Snippet"}
		out, err := p.Web(ctx, WebSearchParams{Query: c.query, NumResults: limit})
		res.err = err
		for _, r := range out {
			mapped = append(mapped, []string{r.URL, r.Title, r.Snippet})
		}
	case "images":
		fields = []string{"Link", "ThumbnailLink", "URL", "Title"}
		out, err := p.Images(ctx, ImageSearchParams{Query: c.query, NumResults: limit, Safe: safe})
		res.err = err
		for _, r := range out {
			mapped = append(mapped, []string{r.Link, r.ThumbnailLink, r.ContextLink, r.Title})
		}
	case "news":
		fields = []string{"URL", "Title", "Snippet", "Source"}
		out, err := p.News(ctx, NewsSearchParams{Query: c.query, NumResults: limit})
		res.err = err
		for _, r := range out {
			mapped = append(mapped, []string{r.URL, r.Title, r.Snippet, r.Source})
		}
	}
	res.mapped = len(mapped)

	rows, timings, perr := degoogRawRows(capt.body)
	res.raw, res.timings = len(rows), timings
	if perr != nil {
		res.bad = append(res.bad, "raw reply did not parse: "+perr.Error())
		return res
	}
	var want [][]string
	for _, row := range rows {
		snippet := degoogStr(row, "snippet")
		if snippet == "" {
			snippet = degoogStr(row, "content")
		}
		switch c.typ {
		case "web":
			if u := degoogEvalAbs(degoogStr(row, "url")); u != "" {
				want = append(want, []string{u, degoogStr(row, "title"), snippet})
			}
		case "images":
			if l := degoogWantImage(degoogStr(row, "imageUrl")); l != "" {
				want = append(want, []string{l, degoogWantImage(degoogStr(row, "thumbnail")), degoogEvalAbs(degoogStr(row, "url")), degoogStr(row, "title")})
			}
		case "news":
			if u := degoogEvalAbs(degoogStr(row, "url")); u != "" {
				want = append(want, []string{u, degoogStr(row, "title"), snippet, degoogStr(row, "source")})
			}
		}
	}
	if len(want) > limit {
		want = want[:limit]
	}
	if res.err != nil {
		if len(want) > 0 {
			res.bad = append(res.bad, fmt.Sprintf("error with %d usable raw rows: %v", len(want), res.err))
		}
		return res
	}
	fid.check(&res.bad, "count", 0, strconv.Itoa(len(mapped)), strconv.Itoa(len(want)))
	for i := 0; i < min(len(mapped), len(want)); i++ {
		for j, field := range fields {
			fid.check(&res.bad, field, i, mapped[i][j], want[i][j])
		}
		for j, field := range fields {
			v := mapped[i][j]
			if strings.Contains(v, "/api/proxy/") {
				res.bad = append(res.bad, fmt.Sprintf("%s[%d] is a proxy path: %s", field, i, v))
			}
			// Equal to raw is not enough: these fields must also be present.
			if v == "" && degoogEvalRequired[c.typ][field] {
				res.bad = append(res.bad, fmt.Sprintf("%s[%d] is empty", field, i))
			}
		}
	}
	if len(mapped) == 0 && len(want) == 0 {
		res.bad = append(res.bad, "no results")
	}
	return res
}

func TestDegoogProviderLiveEval(t *testing.T) {
	base := os.Getenv("DEGOOG_URL")
	if base == "" {
		t.Skip("DEGOOG_URL not set")
	}
	capt := &degoogCapture{base: http.DefaultTransport}
	p := NewDegoogProvider(base, os.Getenv("DEGOOG_API_KEY"), Deps{
		HTTPClient: &http.Client{Timeout: 60 * time.Second, Transport: capt},
		Breaker:    circuit.New(circuit.Config{FailureThreshold: 5, ResetTimeout: 60}),
	})
	ctx := context.Background()
	fid := degoogFidelity{}

	type tally struct{ passed, failed, upstream int }
	perType := map[string]*tally{"web": {}, "images": {}, "news": {}}
	var table strings.Builder
	table.WriteString("\n| # | type | query | safe | raw | mapped | verdict |\n|---|---|---|---|---|---|---|\n")
	for i, c := range degoogEvalCases {
		safes := []string{""}
		if c.typ == "images" {
			safes = degoogEvalSafes
		}
		var r degoogEvalResult
		var safe string
		for _, safe = range safes {
			r = evalDegoogCase(ctx, p, capt, fid, c, safe)
			time.Sleep(500 * time.Millisecond) // stay under upstream engine rate limits
			// Retry another safe setting only when the instance served nothing.
			if !(r.raw == 0 && r.mapped == 0 && errors.Is(r.err, circuit.ErrNonTripping)) {
				break
			}
		}
		tl := perType[c.typ]
		verdict := "PASS"
		switch {
		case r.raw == 0 && r.mapped == 0 && errors.Is(r.err, circuit.ErrNonTripping):
			// The instance itself returned no rows and the provider reported an
			// engine error, as designed. That is upstream availability, not a
			// mapping fault, so it is reported but not scored.
			tl.upstream++
			verdict = fmt.Sprintf("UPSTREAM (instance returned 0 rows, engines %v)", r.timings)
		case r.err == nil && len(r.bad) == 0:
			tl.passed++
		default:
			tl.failed++
			reason := strings.Join(r.bad, "; ")
			if reason == "" && r.err != nil {
				reason = "error: " + r.err.Error()
			}
			verdict = "FAIL: " + reason
		}
		table.WriteString(fmt.Sprintf("| %d | %s | %s | %q | %d | %d | %s |\n", i+1, c.typ, c.query, safe, r.raw, r.mapped, verdict))
	}

	passed, evaluated := 0, 0
	var summary []string
	for _, typ := range []string{"web", "images", "news"} {
		tl := perType[typ]
		scored := tl.passed + tl.failed
		passed += tl.passed
		evaluated += scored
		summary = append(summary, fmt.Sprintf("%s %d/%d scored passed, served %d/%d", typ, tl.passed, scored, scored, scored+tl.upstream))
		if tl.failed > 0 {
			t.Errorf("%s: %d scored cases failed; mapping is deterministic, so every scored case must pass", typ, tl.failed)
		}
		if scored < degoogEvalMinPerType {
			t.Errorf("%s: only %d scored cases, need %d (the instance returned nothing for the rest)", typ, scored, degoogEvalMinPerType)
		}
		if all := scored + tl.upstream; all > 0 && float64(scored)/float64(all) < degoogEvalMinAvailability {
			t.Logf("warning: %s: the instance served %d/%d cases, below %.0f%% (upstream engines, not a mapping fault; check the instance's engines)", typ, scored, all, degoogEvalMinAvailability*100)
		}
	}
	t.Logf("%s\nPer type: %s. Overall %d/%d scored passed.\nField fidelity (mapped equals raw): %s", table.String(), strings.Join(summary, ", "), passed, evaluated, fid)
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
