package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

// TinyFish (tinyfish.ai) Search is a ranked web and news search API behind a
// single GET endpoint. This file implements search.Provider (Web, News); Images
// is not offered by the API.
//
// Facts live-verified against api.search.tinyfish.ai (2026-12-10):
//   - auth is the X-API-Key header; a bad key returns 401 INVALID_API_KEY.
//   - site: operators in the query are honored, so buildQuery's output is sent
//     verbatim (the same chokepoint as the other providers).
//   - one page holds up to 10 results and there is no result-count parameter,
//     so NumResults is applied on the client.
//   - domain_type=news returns dated news; recency_minutes (1-5256000) gives a
//     relative window, including a true one-hour window.
//   - errors use {"error":{"code","message"},"request_id"}.
const (
	tinyfishBaseURL = "https://api.search.tinyfish.ai"

	// tinyfishClientName lets TinyFish attribute requests to this server; it carries no user data.
	tinyfishClientName = "web-researcher-mcp"

	// tinyfishMaxResults is one page of results, the API's per-call maximum.
	tinyfishMaxResults = 10

	// tinyfishMaxQueryRunes is the API's query limit; longer queries get 400.
	tinyfishMaxQueryRunes = 2000

	// tinyfishMaxSnippetRunes caps snippets like Exa's highlights.
	tinyfishMaxSnippetRunes = 500

	// tinyfishMaxResponseBytes bounds the decoded response.
	tinyfishMaxResponseBytes = 5 * 1024 * 1024
)

// TinyFishProvider talks to the TinyFish Search API. It is constructed once per
// process with its own circuit breaker (via Deps), like the other providers.
type TinyFishProvider struct {
	apiKey  string
	baseURL string
	deps    Deps
}

// NewTinyFishProvider creates a TinyFish provider. The key is sent as the
// X-API-Key header on every request and never appears in errors or logs.
func NewTinyFishProvider(apiKey string, deps Deps) *TinyFishProvider {
	return &TinyFishProvider{apiKey: apiKey, baseURL: tinyfishBaseURL, deps: deps}
}

// SetBaseURL overrides the API base URL (used in testing).
func (t *TinyFishProvider) SetBaseURL(base string) { t.baseURL = base }

func (t *TinyFishProvider) Name() string { return "tinyfish" }

func (t *TinyFishProvider) SupportedOperations() []Operation { return opsWebNews }

// Images returns empty without error: TinyFish has no image search. Returning
// an error would trip the breaker and break Router image fallback.
func (t *TinyFishProvider) Images(_ context.Context, _ ImageSearchParams) ([]ImageResult, error) {
	return nil, nil
}

// Web runs a web search. Safe, ExactTerms, ExcludeTerms and Offset have no
// TinyFish equivalent and are ignored.
func (t *TinyFishProvider) Web(ctx context.Context, params WebSearchParams) ([]SearchResult, error) {
	q := url.Values{}
	q.Set("query", buildQuery(params))
	setTinyFishLocale(q, params.Country, params.Language)
	if m := tinyfishRecencyMinutes(params.TimeRange); m > 0 {
		q.Set("recency_minutes", strconv.Itoa(m))
	}

	items, err := t.search(ctx, q)
	if err != nil {
		return nil, err
	}

	limit := clamp(params.NumResults, 1, tinyfishMaxResults)
	results := make([]SearchResult, 0, limit)
	for _, r := range items {
		if len(results) == limit {
			break
		}
		results = append(results, SearchResult{
			Title:       r.Title,
			URL:         r.URL,
			Snippet:     r.snippet(),
			DisplayLink: extractDisplayLink(r.URL),
			PublishedAt: normalizePublishedAt(r.Date, time.Now()),
		})
	}
	return results, nil
}

// News runs a news search (domain_type=news). Source becomes include_domains;
// SortBy, Safe and Offset are ignored.
func (t *TinyFishProvider) News(ctx context.Context, params NewsSearchParams) ([]NewsResult, error) {
	q := url.Values{}
	q.Set("query", params.Query)
	q.Set("domain_type", "news")
	setTinyFishLocale(q, params.Country, params.Language)
	if m := tinyfishRecencyMinutes(params.Freshness); m > 0 {
		q.Set("recency_minutes", strconv.Itoa(m))
	}
	if src := strings.TrimSpace(params.Source); src != "" {
		q.Set("include_domains", src)
	}

	items, err := t.search(ctx, q)
	if err != nil {
		return nil, err
	}

	limit := clamp(params.NumResults, 1, tinyfishMaxResults)
	results := make([]NewsResult, 0, limit)
	for _, r := range items {
		if len(results) == limit {
			break
		}
		source := strings.TrimSpace(r.Publisher)
		if source == "" {
			source = extractDisplayLink(r.URL)
		}
		results = append(results, NewsResult{
			Title:       r.Title,
			URL:         r.URL,
			Source:      source,
			PublishedAt: normalizePublishedAt(r.Date, time.Now()),
			Snippet:     r.snippet(),
		})
	}
	return results, nil
}

// search runs one breaker-wrapped request and returns the usable results:
// those with a title and an absolute http(s) URL. One bad result is skipped;
// the call fails only when the API returned results and none is usable.
func (t *TinyFishProvider) search(ctx context.Context, q url.Values) ([]tinyfishResult, error) {
	query := q.Get("query")
	if strings.TrimSpace(query) == "" || utf8.RuneCountInString(query) > tinyfishMaxQueryRunes {
		return nil, fmt.Errorf("tinyfish: query including site filters must contain 1-%d characters", tinyfishMaxQueryRunes)
	}

	var usable []tinyfishResult
	err := t.deps.Breaker.Execute(func() error {
		resp, err := t.doRequest(ctx, q)
		if err != nil {
			return err
		}
		usable = make([]tinyfishResult, 0, len(resp.Results))
		for _, r := range resp.Results {
			if strings.TrimSpace(r.Title) == "" || !isHTTPURL(r.URL) {
				continue
			}
			usable = append(usable, r)
		}
		if len(resp.Results) > 0 && len(usable) == 0 {
			return errors.New("tinyfish: no usable result URLs or titles")
		}
		return nil
	})
	if errors.Is(err, circuit.ErrCircuitOpen) {
		return nil, fmt.Errorf("tinyfish: %w", circuit.ErrCircuitOpen)
	}
	if err != nil {
		return nil, err
	}
	return usable, nil
}

// doRequest sends the GET request and decodes a bounded response. Redirects
// are not followed. Errors never carry the key or the upstream body: only the
// HTTP status, the API's error code and its request id.
func (t *TinyFishProvider) doRequest(ctx context.Context, q url.Values) (*tinyfishResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.baseURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("tinyfish: invalid search request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", t.apiKey)
	req.Header.Set("X-TF-Client-Name", tinyfishClientName)

	client := *t.deps.HTTPClient
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		// Transport errors carry the request URL, which holds the query; keep
		// them out of the message.
		return nil, errors.New("tinyfish: API request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, tinyfishStatusError(resp, t.apiKey)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, tinyfishMaxResponseBytes+1))
	if errors.Is(err, context.Canceled) {
		return nil, context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, context.DeadlineExceeded
	}
	if err != nil || len(raw) > tinyfishMaxResponseBytes {
		return nil, errors.New("tinyfish: could not read a bounded search response")
	}
	var out tinyfishResponse
	if json.Unmarshal(raw, &out) != nil || out.Results == nil {
		return nil, errors.New("tinyfish: invalid search response")
	}
	return &out, nil
}

// tinyfishStatusError maps a non-200 response to an error. 429 wraps the
// breaker's rate-limit sentinel, honoring Retry-After when sent. The API's
// error code and request id are kept only when they pass safeToken and do not
// contain the key.
func tinyfishStatusError(resp *http.Response, apiKey string) error {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		if after := parseSearchAPIRetryAfter(nil, resp.Header); after > 0 {
			return fmt.Errorf("tinyfish: rate limited (HTTP 429), retry after %ds: %w", int(after.Seconds()), &circuit.RateLimitError{After: after})
		}
		return fmt.Errorf("tinyfish: rate limited (HTTP 429): %w", circuit.ErrRateLimit)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("tinyfish: HTTP %d, check TINYFISH_API_KEY", resp.StatusCode)
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(body, &env)
	msg := fmt.Sprintf("tinyfish: API returned HTTP %d", resp.StatusCode)
	keep := func(s string) string {
		s = safeToken(s)
		if s != "" && apiKey != "" && strings.Contains(s, apiKey) {
			return ""
		}
		return s
	}
	if code := keep(env.Error.Code); code != "" {
		msg += " " + code
	}
	if id := keep(env.RequestID); id != "" {
		msg += " (request " + id + ")"
	}
	return errors.New(msg)
}

// setTinyFishLocale maps ISO country and BCP 47 language onto the API's
// location and language parameters.
func setTinyFishLocale(q url.Values, country, language string) {
	if c := strings.TrimSpace(country); c != "" {
		q.Set("location", strings.ToUpper(c))
	}
	if l := strings.TrimSpace(language); l != "" {
		q.Set("language", l)
	}
}

// tinyfishRecencyMinutes maps the project's time-range vocabulary to
// recency_minutes. Unknown or empty values apply no filter (0).
func tinyfishRecencyMinutes(timeRange string) int {
	switch timeRange {
	case "hour":
		return 60
	case "day":
		return 24 * 60
	case "week":
		return 7 * 24 * 60
	case "month":
		return 30 * 24 * 60
	case "year":
		return 365 * 24 * 60
	default:
		return 0
	}
}

// isHTTPURL reports whether s is an absolute http(s) URL with a host and no
// user info.
func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

// safeToken keeps an upstream identifier only when it is short and made of
// letters, digits, '-' and '_', so nothing else from the response body can
// reach an error message.
func safeToken(s string) string {
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		switch {
		case r == '-', r == '_', r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		default:
			return ""
		}
	}
	return s
}

// --- Response shapes (live-verified field names) ----------------------------

type tinyfishResponse struct {
	Results []tinyfishResult `json:"results"`
}

type tinyfishResult struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Snippet   string `json:"snippet"`
	Date      string `json:"date"`      // RFC3339 or a relative age ("12 hours ago"); may be absent
	Publisher string `json:"publisher"` // news results
}

// snippet returns the result snippet, trimmed and capped on a rune boundary.
func (r tinyfishResult) snippet() string {
	s := strings.TrimSpace(r.Snippet)
	if runes := []rune(s); len(runes) > tinyfishMaxSnippetRunes {
		s = string(runes[:tinyfishMaxSnippetRunes])
	}
	return s
}

var _ Provider = (*TinyFishProvider)(nil)
