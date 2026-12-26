package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

const (
	monidBaseURL = "https://api.monid.ai"
	// monidTimeout bounds one run including polling. The free endpoints have
	// taken over 40s, past the shared client's 30s.
	monidTimeout      = 60 * time.Second
	monidPollInterval = 2 * time.Second
	monidMaxSnippet   = 2000
	monidMaxBody      = 5 * 1024 * 1024
)

// monidFreeLimits is the quota of the free "sft" endpoints.
const monidFreeLimits = "50 per hour and 200 per day, shared by Monid's free social endpoints"

// monidEndpoint names one data endpoint in Monid's catalog.
type monidEndpoint struct {
	provider string
	path     string
	maxLimit int
	free     bool
}

var (
	monidWeb  = monidEndpoint{provider: "search1api", path: "/search", maxLimit: 50}
	monidNews = monidEndpoint{provider: "search1api", path: "/news", maxLimit: 50}
	// monidFree maps a platform name to its free search endpoint.
	monidFree = map[string]monidEndpoint{
		"youtube": {provider: "sft", path: "/free/youtube/search", maxLimit: 10, free: true},
		"reddit":  {provider: "sft", path: "/free/reddit/search", maxLimit: 10, free: true},
		"x":       {provider: "sft", path: "/free/x/search", maxLimit: 20, free: true},
	}
	monidPlatformHosts = map[string]string{
		"youtube.com": "youtube", "youtu.be": "youtube", "m.youtube.com": "youtube",
		"reddit.com": "reddit", "old.reddit.com": "reddit",
		"x.com": "x", "twitter.com": "x",
	}
)

// MonidProvider searches through the Monid data-endpoint marketplace. It can
// cost money per call, so it is used only when named (see ExplicitOnly).
type MonidProvider struct {
	apiKey  string
	baseURL string
	client  *http.Client
	poll    time.Duration
	deps    Deps
	// free guards the free endpoints separately, so trouble with paid searches
	// (rate limit, outage) does not block them, and the reverse.
	free *circuit.Breaker
}

var _ Provider = (*MonidProvider)(nil)

// NewMonidProvider creates a Monid provider. The API key is never logged.
func NewMonidProvider(apiKey string, deps Deps) *MonidProvider {
	var client http.Client
	if deps.HTTPClient != nil {
		client = *deps.HTTPClient // keeps the SSRF-safe transport
	}
	client.Timeout = monidTimeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &MonidProvider{apiKey: apiKey, baseURL: monidBaseURL, client: &client, poll: monidPollInterval, deps: deps, free: circuit.New(deps.Circuit.WithName("monid-free"))}
}

// SetBaseURL overrides the API base URL for tests.
func (p *MonidProvider) SetBaseURL(base string) { p.baseURL = base }

func (p *MonidProvider) Name() string { return "monid" }

func (p *MonidProvider) SupportedOperations() []Operation { return opsWebNews }

func (p *MonidProvider) Images(_ context.Context, _ ImageSearchParams) ([]ImageResult, error) {
	return nil, nil
}

// Web searches the web through search1api. A youtube, reddit or x site uses that
// platform's free endpoint, or search1api when a time range is set because the
// free endpoints cannot filter by time.
func (p *MonidProvider) Web(ctx context.Context, params WebSearchParams) ([]SearchResult, error) {
	if params.Query == "" {
		return nil, fmt.Errorf("monid: query is required")
	}
	sites := params.Sites
	if params.Site != "" {
		sites = []string{params.Site}
	}
	platform := ""
	if len(sites) == 1 {
		platform = monidPlatformHosts[strings.TrimPrefix(strings.ToLower(sites[0]), "www.")]
	}
	if platform != "" && params.TimeRange == "" {
		bare := params
		bare.Site, bare.Sites = "", nil
		return p.searchFree(ctx, platform, buildQuery(bare), params.NumResults)
	}

	q := params
	body := map[string]any{}
	switch {
	case platform != "":
		q.Site, q.Sites = "", nil
		body["search_service"] = platform
	case len(sites) > 0 && bareHosts(sites):
		q.Site, q.Sites = "", nil
		body["include_sites"] = sites
	}
	body["query"] = buildQuery(q)
	return p.searchPaid(ctx, monidWeb, body, params.NumResults, params.TimeRange, params.Language)
}

// News searches news through search1api.
func (p *MonidProvider) News(ctx context.Context, params NewsSearchParams) ([]NewsResult, error) {
	if params.Query == "" {
		return nil, fmt.Errorf("monid: query is required")
	}
	body := map[string]any{"query": params.Query}
	switch {
	case params.Source == "":
	case bareHosts([]string{params.Source}):
		body["include_sites"] = []string{params.Source}
	default:
		body["query"] = params.Query + " site:" + params.Source
	}
	found, err := p.searchPaid(ctx, monidNews, body, params.NumResults, params.Freshness, params.Language)
	if err != nil {
		return nil, err
	}
	results := make([]NewsResult, 0, len(found))
	for _, r := range found {
		results = append(results, NewsResult{Title: r.Title, URL: r.URL, Source: r.DisplayLink, PublishedAt: r.PublishedAt, Snippet: r.Snippet})
	}
	return results, nil
}

func bareHosts(sites []string) bool {
	for _, s := range sites {
		if strings.Contains(s, "/") {
			return false
		}
	}
	return true
}

func (p *MonidProvider) searchPaid(ctx context.Context, ep monidEndpoint, body map[string]any, numResults int, timeRange, language string) ([]SearchResult, error) {
	body["max_results"] = monidLimit(numResults, ep.maxLimit)
	switch timeRange {
	case "hour":
		body["time_range"] = "day" // the narrowest window search1api offers
	case "day", "week", "month", "year":
		body["time_range"] = timeRange
	}
	if language != "" {
		body["language"] = language
	}
	var out struct {
		Results []struct {
			Title     string `json:"title"`
			Link      string `json:"link"`
			Snippet   string `json:"snippet"`
			Published string `json:"published_date"`
		} `json:"results"`
	}
	if err := p.execute(ctx, ep, body, &out); err != nil {
		return nil, err
	}
	now := time.Now()
	results := make([]SearchResult, 0, len(out.Results))
	for _, r := range out.Results {
		results = appendMonidResult(results, SearchResult{
			Title:       r.Title,
			URL:         r.Link,
			Snippet:     r.Snippet,
			PublishedAt: normalizePublishedAt(r.Published, now),
		})
	}
	return results, nil
}

// monidPost is one item from a free endpoint. YouTube answers in "videos",
// Reddit and X in "posts".
type monidPost struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	Subreddit string `json:"subreddit"`
	Channel   struct {
		Name string `json:"name"`
	} `json:"channel"`
	Author struct {
		Handle string `json:"handle"`
	} `json:"author"`
	DurationSeconds int    `json:"durationSeconds"`
	Likes           int    `json:"likes"`
	Comments        int    `json:"comments"`
	Reposts         int    `json:"reposts"`
	Views           int    `json:"views"`
	PostedAt        string `json:"postedAt"`
}

func (p *MonidProvider) searchFree(ctx context.Context, platform, query string, numResults int) ([]SearchResult, error) {
	ep := monidFree[platform]
	maxQuery := 300
	if platform == "youtube" {
		maxQuery = 200
	}
	var out struct {
		Videos []monidPost `json:"videos"`
		Posts  []monidPost `json:"posts"`
	}
	// The endpoint caps the query length, so cut without adding an ellipsis.
	if runes := []rune(query); len(runes) > maxQuery {
		query = string(runes[:maxQuery])
	}
	body := map[string]any{"query": query, "limit": monidLimit(numResults, ep.maxLimit)}
	if err := p.execute(ctx, ep, body, &out); err != nil {
		return nil, err
	}

	now := time.Now()
	items := append(out.Videos, out.Posts...)
	results := make([]SearchResult, 0, len(items))
	for _, it := range items {
		title := it.Title
		var lead []string
		engagement := &EngagementSignals{LikeCount: it.Likes, CommentCount: it.Comments, RepostCount: it.Reposts, ViewCount: it.Views}
		switch platform {
		case "youtube":
			lead = []string{it.Channel.Name, monidDuration(it.DurationSeconds)}
		case "reddit":
			if it.Subreddit != "" {
				lead = []string{"r/" + it.Subreddit}
			}
			engagement.Points, engagement.LikeCount = it.Likes, 0
		case "x":
			title = it.Text
			if it.Author.Handle != "" {
				lead = []string{"@" + it.Author.Handle}
			}
		}
		results = appendMonidResult(results, SearchResult{
			Title:       truncateText(title, 120),
			URL:         it.URL,
			Snippet:     joinNonEmpty(" · ", append(lead, it.Text)...),
			PublishedAt: normalizePublishedAt(it.PostedAt, now),
			Engagement:  engagement,
		})
	}
	return results, nil
}

// appendMonidResult keeps a result only when it has a title and an http(s) URL,
// filling DisplayLink and bounding the snippet.
func appendMonidResult(results []SearchResult, r SearchResult) []SearchResult {
	u, err := url.Parse(r.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || r.Title == "" {
		return results
	}
	r.DisplayLink = u.Hostname()
	r.Snippet = truncateText(r.Snippet, monidMaxSnippet)
	return append(results, r)
}

func joinNonEmpty(sep string, parts ...string) string {
	kept := parts[:0:0]
	for _, s := range parts {
		if s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, sep)
}

func monidDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	if seconds >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

func monidLimit(requested, maxLimit int) int {
	if requested <= 0 {
		requested = 10
	}
	return min(requested, maxLimit)
}

type monidRun struct {
	RunID            string          `json:"runId"`
	Status           string          `json:"status"`
	Output           json.RawMessage `json:"output"`
	ProviderResponse *struct {
		HTTPStatus int `json:"httpStatus"`
	} `json:"providerResponse"`
}

// execute runs one endpoint and decodes its output into out. "Nothing found"
// leaves out empty and returns nil, so it never trips the circuit breaker.
func (p *MonidProvider) execute(ctx context.Context, ep monidEndpoint, body map[string]any, out any) error {
	breaker := p.deps.Breaker
	if ep.free {
		breaker = p.free
	}
	return breaker.Execute(func() error {
		ctx, cancel := context.WithTimeout(ctx, monidTimeout)
		defer cancel()

		payload, err := json.Marshal(map[string]any{
			"provider": ep.provider,
			"endpoint": ep.path,
			"input":    map[string]any{"body": body},
		})
		if err != nil {
			return fmt.Errorf("monid: %w", err)
		}
		status, run, err := p.call(ctx, http.MethodPost, "/v1/run", payload)
		if err != nil {
			return err
		}
		// Asynchronous endpoints answer 202 and are polled until they finish.
		for (run.Status == "READY" || run.Status == "RUNNING") && run.RunID != "" {
			select {
			case <-ctx.Done():
				return fmt.Errorf("monid: run did not finish in time: %w", ctx.Err())
			case <-time.After(p.poll):
			}
			if status, run, err = p.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(run.RunID), nil); err != nil {
				return err
			}
		}

		if run.ProviderResponse != nil && run.ProviderResponse.HTTPStatus >= 400 {
			switch code := run.ProviderResponse.HTTPStatus; code {
			case http.StatusNotFound:
				return nil
			case http.StatusTooManyRequests:
				return monidRateLimit(ep)
			default:
				return fmt.Errorf("monid: upstream source returned HTTP %d", code)
			}
		}
		switch {
		case status == http.StatusTooManyRequests:
			return monidRateLimit(ep)
		case status == http.StatusPaymentRequired:
			return fmt.Errorf("monid: wallet balance is too low (HTTP 402). Top up at https://app.monid.ai/wallet: %w", circuit.ErrNonTripping)
		case status >= http.StatusMultipleChoices:
			return fmt.Errorf("monid: HTTP %d", status)
		case run.Status == "BLOCKED":
			return fmt.Errorf("monid: run blocked by a workspace control (balance, budget or run cap): %w", circuit.ErrNonTripping)
		case run.Status != "COMPLETED":
			return fmt.Errorf("monid: run ended with status %q", truncateText(run.Status, 40))
		}
		if len(run.Output) == 0 {
			return nil
		}
		if err := json.Unmarshal(run.Output, out); err != nil {
			return fmt.Errorf("monid: parse output: %w", err)
		}
		return nil
	})
}

// monidRateLimit explains a 429. The free quota is reported as non-tripping so
// its message reaches the caller and paid searches keep working.
func monidRateLimit(ep monidEndpoint) error {
	if ep.free {
		return fmt.Errorf("monid: free tier limit reached (%s). Retry later or add time_range to use the paid search: %w", monidFreeLimits, circuit.ErrNonTripping)
	}
	return fmt.Errorf("monid: rate limited: %w", circuit.ErrRateLimit)
}

// call performs one API request. The body is decoded whatever the status,
// because synchronous runs mirror the upstream source's status.
func (p *MonidProvider) call(ctx context.Context, method, path string, payload []byte) (int, monidRun, error) {
	var run monidRun
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, run, fmt.Errorf("monid: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, run, fmt.Errorf("monid: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, monidMaxBody+1))
	if err != nil {
		return 0, run, fmt.Errorf("monid: read response: %w", err)
	}
	if len(raw) > monidMaxBody {
		return 0, run, fmt.Errorf("monid: response larger than %d bytes", monidMaxBody)
	}
	if err := json.Unmarshal(raw, &run); err != nil && resp.StatusCode < http.StatusMultipleChoices {
		return 0, run, fmt.Errorf("monid: parse response: %w", err)
	}
	return resp.StatusCode, run, nil
}
