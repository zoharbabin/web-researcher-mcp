package search

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
)

type WebSearchParams struct {
	Query        string
	NumResults   int
	TimeRange    string
	Safe         string
	Language     string
	Country      string
	Site         string
	Sites        []string // ad hoc multi-domain scoping, OR-joined into site: operators by buildQuery (#374); mutually exclusive with Site at the tool boundary
	ExactTerms   string
	ExcludeTerms string
	Offset       int      // pagination offset (provider-specific, ignored when 0)
	ResultFilter string   // comma-separated types to return: web, news, images, videos, discussions, faq (Brave only)
	Goggles      []string // Brave Goggles re-ranking URLs (Brave only; up to 3; ignored by other providers)
	// Depth hints to the router which NumResults tier to apply when NumResults<=0.
	// Values: "quick" (6), "" (12, default), "deep" (20).
	// Providers that do not implement depth tiering silently ignore this field.
	Depth string
}

type ImageSearchParams struct {
	Query         string
	NumResults    int
	Size          string // Google/SearchAPI only (Brave has no documented image size param)
	Type          string // Google/SearchAPI only (Brave has no documented image type param)
	ColorType     string // Google/SearchAPI only
	DominantColor string // Google/SearchAPI only
	FileType      string // Google/SearchAPI only
	Safe          string // SafeSearch level; Brave images accept only off|strict
	Country       string // ISO 3166-1 alpha-2; Brave search & Google cr/lr honor it
	Language      string // BCP 47 (search_lang on Brave, lr on Google)
}

type NewsSearchParams struct {
	Query      string
	NumResults int
	Freshness  string
	SortBy     string // Google only (no documented Brave news sort)
	Source     string // Google only (site: restriction; Brave has no news-source filter)
	Country    string // ISO 3166-1 alpha-2 (Brave news country)
	Language   string // BCP 47 (search_lang on Brave news)
	Safe       string // SafeSearch level; Brave news accepts off|moderate|strict
	Offset     int    // pagination offset 0–9 (Brave news); ignored when 0
}

type SearchResult struct {
	Title         string   `json:"title"`
	URL           string   `json:"url"`
	Snippet       string   `json:"snippet"`
	DisplayLink   string   `json:"displayLink"`
	ExtraSnippets []string `json:"extraSnippets,omitempty"`
	// PublishedAt (#356) is an RFC3339 timestamp normalized by
	// normalizePublishedAt, populated only by providers whose web response
	// carries a date (Google, Tavily, Exa, SearXNG, HackerNews, degoog). Empty
	// when the provider has no date signal. This server never guesses it from
	// snippet/title text; degoog itself may take a date-only value from a date
	// at the start of an engine snippet.
	PublishedAt string `json:"publishedAt,omitempty"`
	// Engagement (#281) carries provider-supplied engagement metrics. Nil
	// when the provider does not surface any — absence means "unavailable",
	// never "zero engagement".
	Engagement *EngagementSignals `json:"engagement,omitempty"`
}

// EngagementSignals carries optional provider-supplied engagement metrics.
// All fields are omitempty — callers must treat absence as "unavailable",
// not "zero engagement". Populated only by providers that natively surface
// these signals (HackerNews: Points/CommentCount; Exa: Score).
type EngagementSignals struct {
	Score        float64 `json:"score,omitempty"`        // relevance/quality score 0-1 (Exa)
	Points       int     `json:"points,omitempty"`       // upvote/karma points (HackerNews)
	CommentCount int     `json:"commentCount,omitempty"` // total comment count
	ReplyCount   int     `json:"replyCount,omitempty"`   // reply/thread depth (future providers)
	LikeCount    int     `json:"likeCount,omitempty"`    // likes/reactions (future providers)
	RepostCount  int     `json:"repostCount,omitempty"`  // reposts/shares (future providers)
	ViewCount    int     `json:"viewCount,omitempty"`    // view/impression count (future providers)
}

type ImageResult struct {
	Title         string `json:"title"`
	Link          string `json:"link"`
	ThumbnailLink string `json:"thumbnailLink,omitempty"`
	DisplayLink   string `json:"displayLink"`
	ContextLink   string `json:"contextLink,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	FileSize      string `json:"fileSize,omitempty"`
}

type NewsResult struct {
	Title         string   `json:"title"`
	URL           string   `json:"url"`
	Source        string   `json:"source"`
	PublishedAt   string   `json:"publishedAt,omitempty"`
	Snippet       string   `json:"snippet"`
	ExtraSnippets []string `json:"extraSnippets,omitempty"`
	// Engagement (#281) mirrors SearchResult.Engagement; nil when the
	// provider does not surface engagement metrics.
	Engagement *EngagementSignals `json:"engagement,omitempty"`
}

// Provider is the core web-search capability: Web, Images, and News.
//
// Capability sentinel: a provider that lacks a sub-capability (e.g. no image
// search) MUST return (nil, nil) from that method — never an error. Returning an
// error for a missing capability would trip the per-provider circuit breaker and
// break Router fallback for that operation. See ExaProvider.Images /
// TavilyProvider.Images for the canonical no-op implementation.
type Provider interface {
	Web(ctx context.Context, params WebSearchParams) ([]SearchResult, error)
	Images(ctx context.Context, params ImageSearchParams) ([]ImageResult, error)
	News(ctx context.Context, params NewsSearchParams) ([]NewsResult, error)
	Name() string
}

// OperationSupport is implemented by providers to declare which operations
// they serve beyond Web (always supported). A provider that stubs Images or
// News (returns nil, nil) leaves that operation out. The Router and the tool
// layer use the declaration to skip providers that cannot serve a request
// instead of treating the stub's empty reply as a real answer.
//
// Every provider in SupportedProviders must implement it
// (TestEveryProviderDeclaresOperations). A provider that does not, such as a
// test double, is assumed to support every operation.
type OperationSupport interface {
	SupportedOperations() []Operation
}

// Operation sets declared by providers.
var (
	opsWeb           = []Operation{OpWeb}
	opsWebNews       = []Operation{OpWeb, OpNews}
	opsWebImagesNews = []Operation{OpWeb, OpImages, OpNews}
)

// Supports reports whether p serves op. Web is always supported. Providers
// that do not implement OperationSupport are assumed to support everything.
func Supports(p Provider, op Operation) bool {
	if op == OpWeb {
		return true
	}
	s, ok := p.(OperationSupport)
	if !ok {
		return true
	}
	for _, o := range s.SupportedOperations() {
		if o == op {
			return true
		}
	}
	return false
}

// UnsupportedOperationError means no provider that was asked can serve the
// operation. It is a configuration problem, not an upstream failure, so it
// never trips a circuit breaker.
type UnsupportedOperationError struct {
	Op Operation
	// Provider is the provider that was asked. Empty when the Router found no
	// capable provider in its routing list.
	Provider string
}

func (e *UnsupportedOperationError) Error() string {
	label := string(e.Op)
	switch e.Op {
	case OpImages:
		label = "image"
	case OpNews:
		label = "news"
	}
	if e.Provider != "" {
		return fmt.Sprintf("provider %q does not support %s search", e.Provider, label)
	}
	return fmt.Sprintf("no configured provider supports %s search", label)
}

// PatentSearcher is an optional interface that providers can implement to
// support structured patent search (e.g. SerpAPI's Google Patents engine).
type PatentSearcher interface {
	Patents(ctx context.Context, params PatentSearchParams) ([]PatentResult, error)
}

type PatentSearchParams struct {
	Query        string
	Assignee     string
	Inventor     string
	CPCCode      string
	PatentOffice string
	YearFrom     int
	YearTo       int
	NumResults   int
}

type PatentResult struct {
	Title    string `json:"title"`
	Number   string `json:"number"`
	URL      string `json:"url"`
	Abstract string `json:"abstract"`
	Assignee string `json:"assignee"`
	Inventor string `json:"inventor,omitempty"`
	Filed    string `json:"filed"`
	Granted  string `json:"granted,omitempty"`
	PDF      string `json:"pdf,omitempty"`
	Status   string `json:"status,omitempty"`
}

// answeredElsewhere reports an answer to a request for an endpoint in
// ALLOW_PRIVATE_HOSTS that a redirect brought from a host that is not listed.
// What a search engine on a listed host returns may open internal sites. That
// trust is for the operator's own host, not for one it redirects to.
func answeredElsewhere(endpoint string, resp *http.Response) bool {
	return resp.Request != nil && resp.Request.URL != nil &&
		scraper.ListedURL(endpoint) && !scraper.ListedURL(resp.Request.URL.String())
}

type Deps struct {
	HTTPClient *http.Client
	Breaker    *circuit.Breaker
	// Circuit carries the operator-configured default breaker thresholds
	// (#468: CIRCUIT_FAILURE_THRESHOLD / CIRCUIT_RESET_TIMEOUT_SECONDS). Every
	// Available*Providers constructor that mints a fresh per-provider breaker
	// uses this instead of a hardcoded literal; the zero value falls back to
	// circuit.New's own defaults (5 failures / 60s), so passing a zero-value
	// Deps.Circuit is safe.
	Circuit circuit.Config
}

// SupportedProviders lists all provider names that can be configured.
var SupportedProviders = []string{"google", "brave", "serper", "searxng", "searchapi", "youcom", "duckduckgo", "tavily", "exa", "hackernews", "reddit", "bluesky", "github", "xquik", "degoog", "monid"}

// ExplicitOnly reports whether a provider can charge per call and so must be
// named by the operator or caller. Routing and fallback never pick it on their own.
func ExplicitOnly(name string) bool { return name == "monid" }

// googleSunset is when Google ends the Custom Search JSON API.
var googleSunset = time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)

// googleRetired reports whether Google keys alone should no longer select the
// Google provider: its API has ended and SEARCH_PROVIDER does not ask for it.
func googleRetired(cfg config.SearchConfig, now time.Time) bool {
	return cfg.ProviderImplicit && !now.Before(googleSunset)
}

// GoogleNotice returns a startup warning for a single-provider setup that
// relies on Google, or "" when there is nothing to say.
func GoogleNotice(cfg config.SearchConfig, now time.Time) string {
	if cfg.Provider != "google" || cfg.GoogleAPIKey == "" || cfg.GoogleCX == "" {
		return ""
	}
	if googleRetired(cfg, now) {
		return "Google's Custom Search JSON API ended on 2027-01-01, so DuckDuckGo is used. Set SEARCH_PROVIDER or SEARCH_ROUTING to choose another provider"
	}
	return "Google's Custom Search JSON API ends on 2027-01-01. Set SEARCH_PROVIDER or SEARCH_ROUTING to another provider"
}

func NewProvider(cfg config.SearchConfig, deps Deps) Provider {
	switch cfg.Provider {
	case "brave":
		return NewBraveProvider(cfg.BraveAPIKey, BraveConfig{ExtraSnippets: cfg.BraveExtraSnippets}, deps)
	case "serper":
		return NewSerperProvider(cfg.SerperAPIKey, deps)
	case "searxng":
		return NewSearXNGProvider(cfg.SearXNGURL, cfg.SearXNGBasicAuth, cfg.SearXNGHeaders, deps)
	case "searchapi":
		return NewSearchAPIProvider(cfg.SearchAPIKey, deps)
	case "youcom":
		return NewYouComProvider(cfg.YouDotComAPIKey, deps)
	case "tavily":
		return NewTavilyProvider(cfg.TavilyAPIKey, deps)
	case "exa":
		return NewExaProvider(cfg.ExaAPIKey, deps)
	case "duckduckgo":
		return NewDuckDuckGoProvider(deps)
	case "hackernews":
		return NewHNProvider(deps)
	case "reddit":
		return NewRedditProvider(deps)
	case "bluesky":
		return NewBlueskyProvider(deps)
	case "github":
		return NewGitHubProvider(cfg.GitHubToken, deps)
	case "xquik":
		return NewXQuikProvider(cfg.XQuikAPIKey, deps)
	case "degoog":
		return NewDegoogProvider(cfg.DegoogURL, cfg.DegoogAPIKey, deps)
	case "monid":
		return NewMonidProvider(cfg.MonidAPIKey, deps)
	default:
		if cfg.GoogleAPIKey != "" && cfg.GoogleCX != "" && !googleRetired(cfg, time.Now()) {
			return NewGoogleProvider(cfg.GoogleAPIKey, cfg.GoogleCX, deps)
		}
		return NewDuckDuckGoProvider(deps)
	}
}

// NewProviderByName creates a single provider by name using the given config.
// Returns nil if the provider cannot be created (missing credentials).
func NewProviderByName(name string, cfg config.SearchConfig, deps Deps) Provider {
	switch name {
	case "google":
		if cfg.GoogleAPIKey != "" && cfg.GoogleCX != "" {
			return NewGoogleProvider(cfg.GoogleAPIKey, cfg.GoogleCX, deps)
		}
	case "brave":
		if cfg.BraveAPIKey != "" {
			return NewBraveProvider(cfg.BraveAPIKey, BraveConfig{ExtraSnippets: cfg.BraveExtraSnippets}, deps)
		}
	case "serper":
		if cfg.SerperAPIKey != "" {
			return NewSerperProvider(cfg.SerperAPIKey, deps)
		}
	case "searxng":
		if cfg.SearXNGURL != "" {
			return NewSearXNGProvider(cfg.SearXNGURL, cfg.SearXNGBasicAuth, cfg.SearXNGHeaders, deps)
		}
	case "searchapi":
		if cfg.SearchAPIKey != "" {
			return NewSearchAPIProvider(cfg.SearchAPIKey, deps)
		}
	case "youcom":
		if cfg.YouDotComAPIKey != "" {
			return NewYouComProvider(cfg.YouDotComAPIKey, deps)
		}
	case "tavily":
		if cfg.TavilyAPIKey != "" {
			return NewTavilyProvider(cfg.TavilyAPIKey, deps)
		}
	case "exa":
		if cfg.ExaAPIKey != "" {
			return NewExaProvider(cfg.ExaAPIKey, deps)
		}
	case "duckduckgo":
		return NewDuckDuckGoProvider(deps)
	case "hackernews":
		return NewHNProvider(deps)
	case "reddit":
		return NewRedditProvider(deps)
	case "bluesky":
		return NewBlueskyProvider(deps)
	case "github":
		return NewGitHubProvider(cfg.GitHubToken, deps)
	case "xquik":
		if cfg.XQuikAPIKey != "" {
			return NewXQuikProvider(cfg.XQuikAPIKey, deps)
		}
	case "degoog":
		if cfg.DegoogURL != "" {
			return NewDegoogProvider(cfg.DegoogURL, cfg.DegoogAPIKey, deps)
		}
	case "monid":
		if cfg.MonidAPIKey != "" {
			return NewMonidProvider(cfg.MonidAPIKey, deps)
		}
	}
	return nil
}

// AvailableProviders returns all providers that can be constructed from the
// given config (i.e., have credentials configured). Each provider gets its own
// circuit breaker for isolation — failures in one provider don't affect others.
func AvailableProviders(cfg config.SearchConfig, deps Deps) map[string]Provider {
	providers := make(map[string]Provider)
	for _, name := range SupportedProviders {
		providerDeps := Deps{
			HTTPClient: deps.HTTPClient,
			Breaker:    circuit.New(deps.Circuit.WithName(name)),
			Circuit:    deps.Circuit,
		}
		if p := NewProviderByName(name, cfg, providerDeps); p != nil {
			providers[name] = p
		}
	}
	return providers
}
