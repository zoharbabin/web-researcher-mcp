package search

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
)

const (
	degoogDefaultResults = 10
	degoogMaxBody        = 5 << 20
	degoogMaxListed      = 8
	degoogMaxTokenLen    = 40
)

// DegoogProvider queries a self-hosted degoog instance through its native JSON
// API (GET /api/search). degoog fans one query out to the engines the operator
// installed, so result quality and coverage depend on that instance.
//
// Error classes (see search and checkEngines):
//   - Instance failures (transport, HTTP status, bad JSON) count toward the
//     provider breaker.
//   - Engine outcomes (no engine ran, every engine failed, a suspect empty
//     image answer) return a degoogEngineError. It wraps
//     circuit.ErrNonTripping, because one breaker serves web, images and
//     news while engines fail per type. The Router still falls back on it.
//
// Safe for concurrent use: fields are read-only after construction.
type DegoogProvider struct {
	baseURL string // no trailing slash
	host    string // hostname of baseURL, redacted from transport errors
	badURL  bool   // baseURL fails config.ValidDegoogURL
	apiKey  string // "" => no Authorization header
	deps    Deps
}

var _ Provider = (*DegoogProvider)(nil)

// NewDegoogProvider creates a degoog provider. baseURL is the instance root
// (for example http://localhost:4444). The API key is sent only as a Bearer
// token and never appears in errors. An invalid baseURL makes every request
// fail with an error that names DEGOOG_URL: in STDIO mode a config error does
// not stop the server.
func NewDegoogProvider(baseURL, apiKey string, deps Deps) *DegoogProvider {
	p := &DegoogProvider{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, deps: deps, badURL: !config.ValidDegoogURL(baseURL)}
	if u, err := url.Parse(p.baseURL); err == nil {
		p.host = u.Hostname()
	}
	return p
}

func (d *DegoogProvider) Name() string { return "degoog" }

// Endpoint is the instance this provider asks.
func (d *DegoogProvider) Endpoint() string { return d.baseURL }

func (d *DegoogProvider) SupportedOperations() []Operation { return opsWebImagesNews }

func (d *DegoogProvider) Web(ctx context.Context, params WebSearchParams) ([]SearchResult, error) {
	q := degoogValues(buildQuery(params), "web", params.Language, params.Country)
	if t := degoogTime(params.TimeRange); t != "" {
		q.Set("time", t)
	}
	limit := degoogLimit(params.NumResults)
	out := make([]SearchResult, 0, limit)
	err := d.deps.Breaker.Execute(func() error {
		resp, err := d.search(ctx, q)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, r := range resp.Results {
			if len(out) == limit {
				break
			}
			link := absHTTPURL(r.URL)
			if link == "" {
				continue
			}
			out = append(out, SearchResult{
				Title:       r.Title,
				URL:         link,
				Snippet:     r.snippet(),
				DisplayLink: link,
				PublishedAt: normalizePublishedAt(r.PublishedAt, now),
			})
		}
		return d.checkEngines("web", resp.EngineTimings, len(out), false)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DegoogProvider) Images(ctx context.Context, params ImageSearchParams) ([]ImageResult, error) {
	q := degoogValues(params.Query, "images", params.Language, params.Country)
	safe := degoogSafeMode(params.Safe)
	if safe != "" {
		q.Set("safeMode", safe)
	}
	limit := degoogLimit(params.NumResults)
	out := make([]ImageResult, 0, limit)
	err := d.deps.Breaker.Execute(func() error {
		resp, err := d.search(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range resp.Results {
			if len(out) == limit {
				break
			}
			link := degoogImageURL(r.ImageURL)
			if link == "" {
				continue
			}
			page := absHTTPURL(r.URL)
			out = append(out, ImageResult{
				Title:         r.Title,
				Link:          link,
				ThumbnailLink: degoogImageURL(r.Thumbnail),
				DisplayLink:   page,
				ContextLink:   page,
			})
		}
		return d.checkEngines("images", resp.EngineTimings, len(out), safe != "")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DegoogProvider) News(ctx context.Context, params NewsSearchParams) ([]NewsResult, error) {
	q := degoogValues(params.Query, "news", params.Language, params.Country)
	if t := degoogNewsTime(params.Freshness); t != "" {
		q.Set("time", t)
	}
	limit := degoogLimit(params.NumResults)
	out := make([]NewsResult, 0, limit)
	err := d.deps.Breaker.Execute(func() error {
		resp, err := d.search(ctx, q)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, r := range resp.Results {
			if len(out) == limit {
				break
			}
			link := absHTTPURL(r.URL)
			if link == "" {
				continue
			}
			out = append(out, NewsResult{
				Title:       r.Title,
				URL:         link,
				Source:      r.Source,
				PublishedAt: normalizePublishedAt(r.PublishedAt, now),
				Snippet:     r.snippet(),
			})
		}
		return d.checkEngines("news", resp.EngineTimings, len(out), false)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// search sends one request and maps every instance-level failure. Only fixed
// parameter names are sent: degoog reads any other key that matches an engine
// id as an engine toggle.
func (d *DegoogProvider) search(ctx context.Context, q url.Values) (*degoogResponse, error) {
	if d.badURL {
		return nil, errDegoogBadURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+"/api/search?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("degoog: build request: %w", stripURLError(err))
	}
	req.Header.Set("Accept", "application/json")
	if d.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiKey)
	}

	resp, err := d.deps.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("degoog: request failed: %w", degoogTransportCause(err, d.host))
	}
	defer resp.Body.Close()
	if answeredElsewhere(d.baseURL, resp) {
		return nil, errors.New("degoog: the instance redirected the search to a host that is not in ALLOW_PRIVATE_HOSTS")
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		// degoog also answers 401 when it cannot load its own settings, so
		// the key is a likely cause, not a certain one.
		if d.apiKey == "" {
			return nil, errors.New("degoog: HTTP 401, the instance refused the request; if it protects search routes, set DEGOOG_API_KEY (degoog also answers 401 when it cannot load its settings)")
		}
		return nil, errors.New("degoog: HTTP 401, the instance refused the request; check that DEGOOG_API_KEY matches the instance's search API key (degoog also answers 401 when it cannot load its settings)")
	case resp.StatusCode == http.StatusForbidden:
		// degoog answers 403 on every route to an IP its honeypot banned. Keep
		// "401" and "unauthorized" out so this is not reported as a bad key.
		return nil, errors.New("degoog: HTTP 403, the instance or a proxy refused this server (degoog bans IPs that hit its honeypot)")
	case resp.StatusCode == http.StatusTooManyRequests:
		if after := parseSearchAPIRetryAfter(nil, resp.Header); after > 0 {
			return nil, fmt.Errorf("degoog: rate limited (HTTP 429), retry after %ds: %w", int(after.Seconds()), &circuit.RateLimitError{After: after})
		}
		return nil, fmt.Errorf("degoog: rate limited (HTTP 429): %w", circuit.ErrRateLimit)
	case resp.StatusCode == http.StatusNotFound:
		return nil, errors.New("degoog: HTTP 404, check that DEGOOG_URL is the instance base URL (no /api or /search path)")
	case resp.StatusCode >= 400:
		return nil, fmt.Errorf("degoog: HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, degoogMaxBody))
	if err != nil {
		return nil, fmt.Errorf("degoog: read response: %w", degoogTransportCause(err, d.host))
	}
	var out degoogResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("degoog: parse response, check that DEGOOG_URL is the instance base URL: %w", err)
	}
	return &out, nil
}

// checkEngines judges the answer after mapping. usable is the number of
// mapped results. It returns nil for a real answer and a degoogEngineError
// when the Router should try the next provider.
func (d *DegoogProvider) checkEngines(typ string, timings []degoogTiming, usable int, safeSent bool) error {
	if usable > 0 {
		return nil
	}
	if len(timings) == 0 {
		msg := "degoog: no engine ran for type " + typ + "; install or enable an engine for this type in degoog"
		if safeSent {
			msg += ". The safe setting can also cause this: degoog skips engines that do not declare support for the requested level"
		}
		return &degoogEngineError{msg: msg}
	}
	var failed []degoogTiming
	allRateLimited := true
	for _, t := range timings {
		// degoog itself treats a missing status as ok.
		if t.Status == "" || t.Status == "ok" {
			continue
		}
		failed = append(failed, t)
		if t.Status != "rate_limited" {
			allRateLimited = false
		}
	}
	switch {
	case len(failed) == len(timings) && allRateLimited:
		// Keep "rate limited" out of the text: the tool layer would map it to
		// a generic "wait 60 seconds", but degoog caches a failed engine run
		// for 2 minutes, so an earlier retry gets the same failure.
		return &degoogEngineError{msg: "degoog: no results for type " + typ + "; every engine is throttled (" + d.engineList(failed) + "). degoog caches this failure for about 2 minutes, so retry after that or use another provider"}
	case len(failed) == len(timings):
		return &degoogEngineError{msg: "degoog: no results for type " + typ + "; every engine failed (" + d.engineList(failed) + ")"}
	case len(failed) > 0:
		return &degoogEngineError{msg: "degoog: no results for type " + typ + "; some engines failed (" + d.engineList(failed) + ")"}
	case typ == "images":
		// Live, DuckDuckGo Images answered ok with 0 results for common
		// queries that other safe settings served, and degoog caches ok runs.
		return &degoogEngineError{msg: "degoog: no usable image results; every engine answered ok but returned nothing usable (degoog may cache this answer for up to 12 hours; try another safe setting or query)"}
	}
	return nil
}

// engineList formats engines as "id=status". Ids come from operator-installed
// extensions, so each token is reduced to a safe character set, cut short,
// and stripped of the API key.
func (d *DegoogProvider) engineList(ts []degoogTiming) string {
	parts := make([]string, 0, min(len(ts), degoogMaxListed)+1)
	for i, t := range ts {
		if i == degoogMaxListed {
			parts = append(parts, fmt.Sprintf("+%d more", len(ts)-degoogMaxListed))
			break
		}
		name := d.safeToken(t.ID)
		if name == "" {
			name = d.safeToken(t.Name)
		}
		if name == "" {
			name = "unknown"
		}
		status := d.safeToken(t.Status)
		if status == "" {
			status = "unknown"
		}
		parts = append(parts, name+"="+status)
	}
	return strings.Join(parts, ", ")
}

// safeToken keeps only [A-Za-z0-9._-], removes the API key, and cuts the
// result to degoogMaxTokenLen. The key is removed after filtering, and until
// none is left, so neither dropped characters nor a key nested inside another
// copy can rebuild it.
func (d *DegoogProvider) safeToken(s string) string {
	s = degoogKeepSafe(s)
	if k := degoogKeepSafe(d.apiKey); k != "" {
		for strings.Contains(s, k) {
			s = strings.ReplaceAll(s, k, "")
		}
	}
	if len(s) > degoogMaxTokenLen {
		s = s[:degoogMaxTokenLen]
	}
	return s
}

func degoogKeepSafe(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// degoogEngineError is an engine-level outcome or a bad DEGOOG_URL. It falls
// back in the Router but never trips a breaker, so an open breaker never hides
// the message. Error() is the message alone, so the sentinel's own text never
// reaches the user.
type degoogEngineError struct{ msg string }

func (e *degoogEngineError) Error() string { return e.msg }
func (e *degoogEngineError) Unwrap() error { return circuit.ErrNonTripping }

var errDegoogBadURL = &degoogEngineError{msg: "degoog: DEGOOG_URL is missing or not a valid base URL; set an absolute http(s) URL with a host and no credentials, query, or fragment (for example http://localhost:4444)"}

// degoogTransportCause keeps the cause of a transport error but drops the
// request URL (the user's query), the dialed address, certificate names and
// the instance host, so none of them reaches LLM-facing text. It also stops a
// query or host such as "401k quota" from matching the tool layer's auth or
// rate-limit checks.
func degoogTransportCause(err error, host string) error {
	err = stripURLError(err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, scraper.ErrSSRFBlocked) {
		return errors.New("SSRF protection blocked the DEGOOG_URL host; a localhost or private address needs its host listed in ALLOW_PRIVATE_HOSTS, and cloud metadata and *.svc.cluster.local hosts are always blocked")
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return errors.New("could not resolve the DEGOOG_URL host")
	}
	var certErr *tls.CertificateVerificationError
	var hostErr x509.HostnameError
	if errors.As(err, &certErr) || errors.As(err, &hostErr) {
		return errors.New("TLS certificate check failed for the DEGOOG_URL host")
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		err = opErr.Err
	}
	// Other errors can still name the host, for example the SSRF-safe
	// dialer's "no IP addresses found for <host>".
	if msg := redactHost(err.Error(), host); msg != err.Error() {
		return errors.New(msg)
	}
	return err
}

// redactHost replaces each whole-word host in s with "the DEGOOG_URL host".
// A match inside a longer word (host "h" in "scheme") is left alone.
func redactHost(s, host string) string {
	if host == "" {
		return s
	}
	var b strings.Builder
	last := 0
	for i := 0; ; {
		k := strings.Index(s[i:], host)
		if k < 0 {
			break
		}
		i += k
		j := i + len(host)
		if (i == 0 || !hostNameByte(s[i-1])) && (j == len(s) || !hostNameByte(s[j])) {
			b.WriteString(s[last:i])
			b.WriteString("the DEGOOG_URL host")
			last, i = j, j
		} else {
			i++
		}
	}
	b.WriteString(s[last:])
	return b.String()
}

func hostNameByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
}

// stripURLError returns the cause of a *url.Error without the request URL.
func stripURLError(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Err
	}
	return err
}

func degoogValues(query, typ, lang, country string) url.Values {
	q := url.Values{}
	q.Set("q", query)
	q.Set("type", typ)
	if lang = strings.TrimSpace(lang); lang != "" {
		q.Set("lang", lang)
	}
	// degoog validates and uppercases region itself and drops bad values.
	if country = strings.TrimSpace(country); country != "" {
		q.Set("region", country)
	}
	return q
}

// degoogTime passes a known time range through and drops anything else
// ("any" is degoog's default, "custom" needs dates this server never sends).
func degoogTime(v string) string {
	switch v {
	case "hour", "day", "week", "month", "year":
		return v
	}
	return ""
}

// degoogNewsTime maps news "hour" to "day". DuckDuckGo News and Brave News
// have no hour filter and treat it as no time filter at all, so "day" is the
// closest window every news engine honors. The news tool warns about this.
func degoogNewsTime(v string) string {
	if v == "hour" {
		return "day"
	}
	return degoogTime(v)
}

// degoogSafeMode maps the image safe setting. Unknown or empty values are not
// sent, which keeps the instance default.
func degoogSafeMode(safe string) string {
	switch safe {
	case "off":
		return "off"
	case "medium":
		return "moderate"
	case "high":
		return "on"
	}
	return ""
}

func degoogLimit(n int) int {
	if n <= 0 {
		return degoogDefaultResults
	}
	return n
}

// degoogImageURL turns degoog's signed proxy path
// (/api/proxy/image?url=<original>&sig=...) into the original image URL. A
// non-proxy value is kept only when it is already an absolute http(s) URL, so
// an instance-relative path is never returned.
func degoogImageURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	if strings.HasSuffix(u.Path, "/api/proxy/image") {
		return absHTTPURL(u.Query().Get("url"))
	}
	return absHTTPURL(raw)
}

// absHTTPURL returns raw when it is an absolute http(s) URL with a host.
func absHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return raw
}

type degoogResponse struct {
	Results       []degoogResult `json:"results"`
	EngineTimings []degoogTiming `json:"engineTimings"`
}

type degoogResult struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Snippet     string `json:"snippet"`
	Content     string `json:"content"`
	Source      string `json:"source"`
	PublishedAt string `json:"publishedAt"`
	Thumbnail   string `json:"thumbnail"`
	ImageURL    string `json:"imageUrl"`
}

func (r degoogResult) snippet() string {
	if r.Snippet != "" {
		return r.Snippet
	}
	return r.Content
}

type degoogTiming struct {
	Name   string `json:"name"`
	ID     string `json:"id"`
	Status string `json:"status"`
}
