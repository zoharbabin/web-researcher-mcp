package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/content"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// newsArticleOutput is search.NewsResult plus a typed source-type
// classification (#524). news_search has no scraped body/structured signals
// to feed content.ClassifySource, so only the URL-host heuristic applies —
// still enough to flag social-media reposts (Facebook/Instagram/X/etc.) that
// otherwise surface unmarked alongside real outlet articles, especially with
// time_range=day.
type newsArticleOutput struct {
	Title         string                    `json:"title"`
	URL           string                    `json:"url"`
	Source        string                    `json:"source"`
	PublishedAt   string                    `json:"publishedAt,omitempty"`
	Snippet       string                    `json:"snippet"`
	ExtraSnippets []string                  `json:"extraSnippets,omitempty"`
	Engagement    *search.EngagementSignals `json:"engagement,omitempty"`
	SourceType    string                    `json:"sourceType,omitempty"`
	IsSocialMedia bool                      `json:"isSocialMedia,omitempty"`
}

// newsDateSortRelevanceWarning returns an advisory for issue #642: Google's
// Custom Search JSON API `sort` param (docs: "sort by date. Example:
// sort=date") is a literal chronological reorder with no relevance
// weighting — sort_by="date" is honored only by Google (Brave ignores it),
// so requesting it there trades relevance for strict recency. On a broad,
// non-named-entity query this can surface recently-modified but topically
// unrelated corporate/government pages ahead of real news coverage. This is
// documented Google API behavior, not a bug this tool can code around, so the
// fix is an honest warning rather than silently reordering or dropping
// results (which risks hiding legitimate outlets absent from our small
// known-news-domain list). Fires only when none of the returned articles
// classified as a recognized news publication — the specific failure
// signature reported in #642 — never on a mixed or all-news result set.
func newsDateSortRelevanceWarning(sortBy, providerUsed string, articles []newsArticleOutput) string {
	if sortBy != "date" || providerUsed != "google" || len(articles) == 0 {
		return ""
	}
	for _, a := range articles {
		if a.SourceType == content.SourceTypeNews {
			return ""
		}
	}
	return "sort_by=\"date\" tells Google to order results strictly by date, replacing its relevance ranking (Google's documented Custom Search API behavior, not a bug in this tool). For broad queries this can surface recently-modified but topically unrelated pages ahead of real news coverage. None of these results matched a recognized news domain — try a more specific query, or omit sort_by to use Google's default relevance ranking."
}

// newsHourGranularityWarning returns an advisory for issue #665: some
// provider APIs have no hour-level date restriction and collapse
// time_range="hour" to a 24h day window, byte-for-byte identical to
// time_range="day" (see mapTimeRange in internal/search/google.go and
// mapYouComFreshness in internal/search/youcom.go, degoogNewsTime in
// internal/search/degoog.go). This is a genuine
// upstream API constraint the mapping already handles correctly, not a bug;
// the gap is that nothing told the caller their "hour" request silently
// became a 24h window. Fires only when the caller explicitly asked for
// "hour" granularity against a provider known to collapse it.
func newsHourGranularityWarning(timeRange, providerUsed string) string {
	if timeRange != "hour" {
		return ""
	}
	switch providerUsed {
	case "google":
		return "time_range=\"hour\" was requested, but Google's Custom Search API has no hour-level date restriction — it fell back to day granularity (results from the last 24 hours), identical to time_range=\"day\". This is a hard limitation of Google's API, not an approximation. Use a different provider (e.g. brave) if strict last-hour freshness matters."
	case "youcom":
		return "time_range=\"hour\" was requested, but You.com's Search API has no hour-level freshness value — it fell back to day granularity (results from the last 24 hours), identical to time_range=\"day\". This is a hard limitation of You.com's API, not an approximation."
	case "degoog":
		return "time_range=\"hour\" was requested, but some degoog news engines (DuckDuckGo News, Brave News) have no hour filter and would drop the time filter entirely, so this server sent \"day\" instead (results from the last 24 hours). Use searchapi, which has a real hour cutoff, if strict last-hour freshness matters."
	default:
		return ""
	}
}

func classifyNewsResults(results []search.NewsResult) []newsArticleOutput {
	out := make([]newsArticleOutput, 0, len(results))
	for _, r := range results {
		cls := content.ClassifySource(r.URL, 0, content.StructuredSignals{}, "", "")
		out = append(out, newsArticleOutput{
			Title:         r.Title,
			URL:           r.URL,
			Source:        r.Source,
			PublishedAt:   r.PublishedAt,
			Snippet:       r.Snippet,
			ExtraSnippets: r.ExtraSnippets,
			Engagement:    r.Engagement,
			SourceType:    cls.SourceType,
			IsSocialMedia: cls.SourceType == content.SourceTypeSocial,
		})
	}
	return out
}

type newsSearchInput struct {
	Query      string `json:"query" jsonschema:"Topic or event to find news about. Use specific terms for precision (e.g. 'OpenAI GPT-5 release' not 'AI news').,required"`
	NumResults int    `json:"num_results,omitempty" jsonschema:"Number of articles to return (1-50, default: 5). Brave returns up to 50; Google up to 10."`
	TimeRange  string `json:"time_range,omitempty" jsonschema:"Restrict to a time period. Default: week."`
	SortBy     string `json:"sort_by,omitempty" jsonschema:"Sort order (date = newest first). Default: relevance. Google only — Brave news has no sort param and ignores it. Date sort discards Google's relevance ranking, so broad/generic queries can surface non-news pages; prefer default relevance unless strict recency ordering is required."`
	NewsSource string `json:"news_source,omitempty" jsonschema:"Restrict to a specific news outlet domain (e.g. reuters.com, bbc.co.uk). Google only — Brave news has no source filter and ignores it."`
	Country    string `json:"country,omitempty" jsonschema:"Country to localize results to, ISO 3166-1 alpha-2 (e.g. 'us', 'gb'). Honored by Brave news and degoog (region)."`
	Language   string `json:"language,omitempty" jsonschema:"Language to scope results to, BCP 47 / 2-letter code (e.g. 'en', 'de'). Honored by Brave news (search_lang) and degoog (lang)."`
	Safe       string `json:"safe,omitempty" jsonschema:"SafeSearch level. Honored by Brave news."`
	Provider   string `json:"provider,omitempty" jsonschema:"Force a specific search provider. Omit to use configured default."`
	SessionID  string `json:"sessionId,omitempty" jsonschema:"Link results to a sequential_search session. Sources are automatically recorded for recovery after context loss."`
}

func registerNewsSearch(srv *mcp.Server, deps Dependencies) {
	inputSchema := mustSchemaFor[newsSearchInput]()
	inputSchema.Properties["time_range"].Enum = newsTimeRangeEnum()
	inputSchema.Properties["sort_by"].Enum = sortByRelevanceDateEnum()
	inputSchema.Properties["safe"].Enum = newsSafeEnum()
	inputSchema.Properties["provider"].Enum = webProviderEnum()
	addTool(srv, &mcp.Tool{
		Name:         "news_search",
		Description:  "Find recent news articles on any topic, returning each article's headline, source, publish time, and snippet. Defaults to the past week, but the freshness window is tunable for breaking news or for looking further back, and results can be limited to a single outlet. Reach for this when recency matters; use web_search for general content, academic_search for research papers, or search_and_scrape when you need the full article text. Errors come back as structured JSON. Results refresh every 15 minutes.",
		Annotations:  readOnlyAnnotations(true, true),
		InputSchema:  inputSchema,
		OutputSchema: newsSearchOutputSchema,
	}, func(ctx context.Context, req *mcp.CallToolRequest, input newsSearchInput) (*mcp.CallToolResult, any, error) {
		start := time.Now()

		input.Query = strings.TrimSpace(input.Query)
		if input.Query == "" {
			return toolError("query is required"), nil, nil
		}

		numResults := input.NumResults
		if numResults > maxNewsResults {
			numResults = maxNewsResults
		}
		if numResults <= 0 {
			numResults = 5
		}
		freshness := input.TimeRange
		if freshness == "" {
			freshness = "week"
		}
		sortBy := input.SortBy
		if sortBy == "" {
			sortBy = "relevance"
		}

		// Include provider + locale/safe so different providers / regions / safe
		// levels never collide on the same query (idempotency + consistency).
		cacheKey := searchCacheKey("news", input.Query, numResults, freshness, sortBy, input.NewsSource, input.Country, input.Language, input.Safe, input.Provider)
		if cached, meta, ok := deps.Cache.GetWithMeta(ctx, cacheKey); ok {
			deps.Metrics.RecordToolCall("news_search", time.Since(start), nil, "", true)
			rt := routingMeta(search.RoutingDecision{}, time.Since(start), true)
			auditToolCallQuery(ctx, deps, "news_search", time.Since(start), nil, "", "", map[string]any{"cache_hit": true, "routing": rt})
			return withRoutingMeta(cachedResultWithMeta(cached, meta), rt), nil, nil
		}

		provider, substituted, errResult := resolveProviderFor(deps, input.Provider, search.OpNews)
		if errResult != nil {
			return errResult, nil, nil
		}

		traceCtx, trace := search.NewRoutingTrace(ctx)
		results, err := coalescedFetch(ctx, deps, cacheKey, func() ([]search.NewsResult, error) {
			return provider.News(traceCtx, search.NewsSearchParams{
				Query:      input.Query,
				NumResults: numResults,
				Freshness:  freshness,
				SortBy:     sortBy,
				Source:     input.NewsSource,
				Country:    input.Country,
				Language:   input.Language,
				Safe:       input.Safe,
			})
		})
		if err != nil {
			var unsupported *search.UnsupportedOperationError
			if errors.As(err, &unsupported) {
				deps.Metrics.RecordToolCall("news_search", time.Since(start), err, "unsupported_operation", false)
				auditToolCall(ctx, deps, "news_search", time.Since(start), err, "unsupported_operation")
				return unsupportedOperationResponse(deps, unsupported.Op, unsupported.Provider), nil, nil
			}
			errCode := "upstream_error"
			if isRateLimitError(err) {
				errCode = "rate_limited"
			}
			deps.Metrics.RecordToolCall("news_search", time.Since(start), err, errCode, false)
			auditToolCall(ctx, deps, "news_search", time.Since(start), err, errCode)
			return upstreamErrorResponse("news search", err), nil, nil
		}
		decision := trace.Decision()
		rt := routingMeta(decision, time.Since(start), false)

		articles := classifyNewsResults(results)
		output := map[string]any{
			"articles":    articles,
			"query":       input.Query,
			"resultCount": len(results),
			"trust":       untrustedContentTrust,
		}

		effectiveProvider := decision.ProviderUsed
		if effectiveProvider == "" {
			effectiveProvider = provider.Name()
		}

		// Zero-result recovery hints (issue #100): same ZeroResultHints shape as
		// web/academic/patent. Only configured + healthy alternatives suggested.
		if len(results) == 0 {
			used := hintProviderName(provider)
			output["hints"] = buildNewsHints(input, freshness, used, healthyAlternatives(deps, used, search.OpNews))
		}

		var warnings []string
		if substituted != "" {
			warnings = append(warnings, substitutedProviderWarning(substituted, effectiveProvider, "news"))
		}
		if w := newsDateSortRelevanceWarning(sortBy, effectiveProvider, articles); w != "" {
			warnings = append(warnings, w)
		}
		if w := newsHourGranularityWarning(input.TimeRange, effectiveProvider); w != "" {
			warnings = append(warnings, w)
		}
		if len(warnings) > 0 {
			output["warning"] = strings.Join(warnings, " ")
		}

		jsonBytes, _ := json.Marshal(output)
		deps.Cache.Set(ctx, cacheKey, jsonBytes, 15*time.Minute)
		deps.Metrics.RecordToolCall("news_search", time.Since(start), nil, "", false)
		auditToolCallQuery(ctx, deps, "news_search", time.Since(start), nil, "", "", map[string]any{"routing": rt})

		if input.SessionID != "" {
			trackSources(ctx, deps, input.SessionID, newsResultsToSources(results))
		}

		return withRoutingMeta(structuredResult(jsonBytes), rt), nil, nil
	})
}
