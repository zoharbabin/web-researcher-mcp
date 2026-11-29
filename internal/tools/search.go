package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/consent"
	"github.com/zoharbabin/web-researcher-mcp/internal/metrics"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// maxNumResults is the documented (jsonschema 1-10) upper bound on result count,
// enforced server-side at the tool boundary so a request can't drive unbounded
// goroutine fan-out or upstream-provider billing regardless of provider behavior
// (defense-in-depth; OWASP Agentic ASI06).
const maxNumResults = 10

// maxImageResults / maxNewsResults are the link-only count ceilings for
// image_search / news_search. These tools return provider links (no per-result
// scraping fan-out), so they can safely expose the providers' larger documented
// maxima — Brave allows up to 200 images (F6) and 50 news articles (F7) — while
// still bounding upstream billing at the tool edge.
const (
	maxImageResults = 200
	maxNewsResults  = 50
)

type webSearchInput struct {
	Query        string   `json:"query" jsonschema:"The search query text (1-500 chars). Be specific with key terms and qualifiers for better results.,required"`
	NumResults   int      `json:"num_results,omitempty" jsonschema:"Number of results to return (1-10). Default: 5. Higher values increase latency."`
	TimeRange    string   `json:"time_range,omitempty" jsonschema:"Restrict to a time period. Omit for all-time results."`
	Safe         string   `json:"safe,omitempty" jsonschema:"SafeSearch level. Default: medium."`
	Language     string   `json:"language,omitempty" jsonschema:"Filter by language using ISO 639-1 code (e.g. en, fr, de)."`
	Site         string   `json:"site,omitempty" jsonschema:"Restrict to a single domain (e.g. stackoverflow.com). Cannot combine with sites."`
	Sites        []string `json:"sites,omitempty" jsonschema:"Restrict to a set of domains (up to 10, OR-joined), e.g. [\"stackoverflow.com\", \"github.com\"]. Cannot combine with site."`
	ExactTerms   string   `json:"exact_terms,omitempty" jsonschema:"Phrase that must appear verbatim in results."`
	ExcludeTerms string   `json:"exclude_terms,omitempty" jsonschema:"Terms to exclude from results (space-separated)."`
	Country      string   `json:"country,omitempty" jsonschema:"Bias results toward a country using ISO 3166-1 alpha-2 code (e.g. US, GB). Localization strength is provider-dependent: it shifts ranking toward local results, it does not guarantee every result originates from that country."`
	Lens         string   `json:"lens,omitempty" jsonschema:"Focus your search on trusted sites in a specific field: docs, academic, academic-extended, clinical, security, investigative_records, programming, devops, news, tech, legal, medical, finance, science, government, awesome-lists. For engineering/API questions use docs (official references) or programming (docs, tutorials, Q&A) — tech is technology news and industry journalism, not engineering documentation. Only one lens can be active at a time (overrides the site/sites parameters)."`
	Provider     string   `json:"provider,omitempty" jsonschema:"Choose which search engine to use for this query. Leave empty to use the default. Returns an error if the chosen provider isn't set up."`
	SessionID    string   `json:"sessionId,omitempty" jsonschema:"Link results to a sequential_search session. Sources are automatically recorded in the session for recovery after context loss."`
	Claim        string   `json:"claim,omitempty" jsonschema:"When you are checking a specific claim, set claim. Each result is evaluated against its title, snippet, and extra snippets and gains a claimSignal (the most claim-relevant sentence found), so you can choose which pages to read; for full-text evidence use search_and_scrape with claim. Evidence only — the server never decides supports/contradicts."`
}

func registerWebSearch(srv *mcp.Server, deps Dependencies) {
	inputSchema := mustSchemaFor[webSearchInput]()
	inputSchema.Properties["time_range"].Enum = webTimeRangeEnum()
	inputSchema.Properties["safe"].Enum = webSafeEnum()
	inputSchema.Properties["provider"].Enum = webProviderEnum()
	addTool(srv, &mcp.Tool{
		Name:         "web_search",
		Description:  "Search the web and get a list of relevant pages with titles and snippets — without reading the full page content. Narrow results to one domain with the site parameter. When the question belongs to a field (docs, security, government, academic, and so on), set lens to search trusted sites for that field (see the lens parameter for the full list). Use search_and_scrape if you need full page text, news_search for current events, or academic_search for research papers. Results stay fresh for 30 minutes; use time_range to get more recent results. Snippets are not the full source — use scrape_page before asserting a claim. Zero results do not confirm a fact is false.",
		Annotations:  readOnlyAnnotations(true, true),
		InputSchema:  inputSchema,
		OutputSchema: webSearchOutputSchema,
	}, func(ctx context.Context, req *mcp.CallToolRequest, input webSearchInput) (*mcp.CallToolResult, any, error) {
		start := time.Now()

		input.Query = strings.TrimSpace(input.Query)
		if input.Query == "" {
			return toolError("query is required"), nil, nil
		}
		if len(input.Query) > 500 {
			return toolError("query must be 500 characters or less"), nil, nil
		}
		if input.Site != "" && len(input.Sites) > 0 {
			return toolError("site and sites cannot be combined — use one or the other"), nil, nil
		}
		if len(input.Sites) > 0 {
			if len(input.Sites) > search.MaxSiteDomains {
				return toolError(fmt.Sprintf("sites accepts at most %d domains", search.MaxSiteDomains)), nil, nil
			}
			for i, d := range input.Sites {
				if err := search.ValidateSiteDomain(d); err != nil {
					return toolError(fmt.Sprintf("sites[%d]: %s", i, err)), nil, nil
				}
			}
		}

		numResults := input.NumResults
		// Requested count above the ceiling, captured before the clamp below so the
		// response body can tell the caller their request was reduced (#624) — an
		// unset/in-range value (<=0 or <=maxNumResults) needs no such signal.
		requestedOverLimit := numResults > maxNumResults
		if numResults <= 0 {
			numResults = 5
		}
		if numResults > maxNumResults {
			numResults = maxNumResults // clamp to the documented ceiling (defense-in-depth, ASI06)
		}

		// The cache key MUST include every result-affecting parameter — most
		// importantly the provider, so two providers queried with the same terms
		// do not collide and serve each other's cached results (idempotency +
		// consistency across calls).
		cacheKey := searchCacheKey("web", input.Query, numResults, input.TimeRange, input.Safe, input.Language, input.Site, strings.Join(input.Sites, ","), input.Lens, input.Provider, input.ExactTerms, input.ExcludeTerms, input.Country, input.Claim)
		if cached, meta, ok := deps.Cache.GetWithMeta(ctx, cacheKey); ok {
			deps.Metrics.RecordToolCall("web_search", time.Since(start), nil, "", true)
			rt := routingMeta(search.RoutingDecision{}, time.Since(start), true)
			auditToolCallQuery(ctx, deps, "web_search", time.Since(start), nil, "", input.Query, map[string]any{"cache_hit": true, "routing": rt})
			cachedResult := cachedResultWithMeta(cached, meta)
			if requestedOverLimit {
				cachedResult = withRequestedNumResults(cachedResult, input.NumResults)
			}
			return withRoutingMeta(cachedResult, rt), nil, nil
		}

		params := search.WebSearchParams{
			Query:        input.Query,
			NumResults:   numResults,
			TimeRange:    input.TimeRange,
			Safe:         input.Safe,
			Language:     input.Language,
			Country:      input.Country,
			Site:         input.Site,
			Sites:        input.Sites,
			ExactTerms:   input.ExactTerms,
			ExcludeTerms: input.ExcludeTerms,
		}

		if input.Lens != "" {
			registry := search.GetLensRegistry()
			lensData, ok := registry.Get(input.Lens)
			if !ok {
				return toolError(fmt.Sprintf("unknown lens: %s. Available: %v", input.Lens, registry.List())), nil, nil
			}

			// A lens OVERRIDES the site/sites parameters (per the schema contract):
			// the lens already scopes the search to its own domain set, so a
			// sibling site: filter would AND with it and over-constrain to nothing.
			// Clear both on BOTH paths — the CX engine is itself the scope, the
			// Goggle re-ranks server-side at Brave, and the operator-injection path
			// bakes the lens domains into the query.
			params.Site = ""
			params.Sites = nil
			if lensData.CX != "" {
				params.Query = input.Query
			} else {
				params.Query = registry.BuildSiteQuery(input.Query, lensData)
			}
			if lensData.Goggle != "" {
				params.Goggles = []string{lensData.Goggle}
			}
		}

		provider, errResult := resolveProvider(deps, input.Provider)
		if errResult != nil {
			return errResult, nil, nil
		}

		// Install a routing trace so a multi-provider Router records which
		// provider served, what was attempted, and whether a fallback fired
		// (#58). A non-Router provider leaves the trace empty (no routing _meta).
		traceCtx, trace := search.NewRoutingTrace(ctx)
		// Install a result-meta collector so a provider can surface a pagination
		// signal (Brave's more_results_available, F8) into _meta without it ever
		// entering the result body. Empty for providers that emit nothing.
		metaCtx, resultMeta := search.NewResultMeta(traceCtx)
		results, err := coalescedFetch(ctx, deps, cacheKey, func() ([]search.SearchResult, error) {
			return provider.Web(metaCtx, params)
		})
		if err != nil {
			errCode := "upstream_error"
			if isRateLimitError(err) {
				errCode = "rate_limited"
			}
			deps.Metrics.RecordToolCall("web_search", time.Since(start), err, errCode, false)
			auditToolCallQuery(ctx, deps, "web_search", time.Since(start), err, errCode, input.Query, nil)
			return upstreamErrorResponse("search", err), nil, nil
		}
		rt := routingMeta(trace.Decision(), time.Since(start), false)

		urls := make([]string, len(results))
		for i, r := range results {
			urls[i] = r.URL
		}

		output := map[string]any{
			"urls":        urls,
			"query":       input.Query,
			"resultCount": len(results),
			"results":     results,
			"trust":       untrustedContentTrust,
		}

		// Enrich results with domain reputation (#198) and optional claim signal
		// (#66). enrichResultsWithReputation always attaches sourceReputation for
		// known hosts (descriptive, never gates/reorders) and adds claimSignal
		// when a claim is set — one pass covers both enhancements.
		output["results"] = enrichResultsWithReputation(results, input.Claim)

		// Zero-result recovery hints (issue #100): reuse the shared
		// ZeroResultHints machinery (parity with academic_search/patent_search).
		// Only configured + healthy alternative providers are suggested.
		if len(results) == 0 {
			used := hintProviderName(provider)
			output["hints"] = buildWebHints(input, used, healthyAlternatives(deps, used, search.OpWeb))
		}

		const webSearchTTL = 30 * time.Minute
		jsonBytes, _ := json.Marshal(output)
		deps.Cache.Set(ctx, cacheKey, jsonBytes, webSearchTTL)
		deps.Metrics.RecordToolCall("web_search", time.Since(start), nil, "", false)
		auditToolCallQuery(ctx, deps, "web_search", time.Since(start), nil, "", input.Query, map[string]any{"result_count": len(results), "routing": rt})

		if input.SessionID != "" {
			trackSources(ctx, deps, input.SessionID, searchResultsToSources(results))
		}

		moreVal, moreOK := resultMeta.MoreResultsAvailable()
		freshRes := freshResult(jsonBytes, webSearchTTL)
		if requestedOverLimit {
			freshRes = withRequestedNumResults(freshRes, input.NumResults)
		}
		return withMoreResults(withRoutingMeta(freshRes, rt), moreVal, moreOK), nil, nil
	})
}

func searchCacheKey(toolName string, parts ...any) string {
	h := sha256.New()
	h.Write([]byte(toolName))
	// Version segment: bump whenever the cached response SHAPE changes so a
	// post-upgrade cache hit can never serve a blob missing a new field. v2
	// added the "trust" untrusted-content marker to every search-family output;
	// v3 added the optional zero-result "hints" object to web_search/news_search
	// (#100); v4 added sourceReputation to every web_search result (#198); v5
	// added publishedAt to every web_search result (#356); v6 added the
	// optional engagement signals object to web_search/news_search results (#281).
	h.Write([]byte("|v6"))
	for _, p := range parts {
		fmt.Fprintf(h, "|%v", p)
	}
	return "search:" + hex.EncodeToString(h.Sum(nil))[:32]
}

// auditToolCall is the shared audit sink for tool handlers. It builds a
// tool_call event, correlates it with the request via
// auth.RequestIDFromContext (H6), and records duration/success/error. The
// error string is passed through audit.MaskSecrets so credentials echoed by
// upstream errors never persist. This signature is used by every tool; the
// query-bearing variant auditToolCallQuery layers privacy-gated metadata on top.
func auditToolCall(ctx context.Context, deps Dependencies, toolName string, duration time.Duration, err error, errCode string) {
	auditToolCallQuery(ctx, deps, toolName, duration, err, errCode, "", nil)
}

// auditToolDenial records a refused tool call (no_consent / not_member /
// unauthenticated) on the highest-sensitivity tools so refusals are visible in
// both the audit trail and Prometheus, with metrics PARITY against successes.
// It emits Success=false + the errCode WITHOUT a synthetic error message (the
// reason is the errCode), then records the tool-call metric. No PII: only the
// identity-from-context and the errCode are recorded, never tool input.
func auditToolDenial(ctx context.Context, deps Dependencies, toolName string, duration time.Duration, errCode string) {
	if deps.Auditor != nil {
		event := audit.NewEvent("tool_call", auth.TenantIDFromContext(ctx), auth.UserIDFromContext(ctx))
		event.ToolName = toolName
		if rid := auth.RequestIDFromContext(ctx); rid != "" {
			event.RequestID = rid
		}
		event.Duration = duration.Milliseconds()
		event.Success = false
		event.ErrorCode = errCode
		event.SourceIP = auth.SourceIPFromContext(ctx)
		deps.Auditor.Log(event)
	}
	if deps.Metrics != nil {
		// errCode marks it as an error in the per-tool metrics; nil error keeps
		// the message out (the code is the reason). cacheHit=false.
		deps.Metrics.RecordToolCall(toolName, duration, errSentinel(errCode), errCode, false)
	}
}

// errSentinel wraps an errCode as a minimal error so RecordToolCall classifies
// the call as a failure in mcp_tool_calls_errors_total without leaking detail.
type errSentinel string

func (e errSentinel) Error() string { return string(e) }

// recordToolCall is a nil-safe wrapper over deps.Metrics.RecordToolCall.
// deps.Metrics is optional in this package (minimal embeddings/tests may leave
// it unset), so callers route through here to avoid a nil-pointer panic.
func recordToolCall(deps Dependencies, tool string, dur time.Duration, err error, errCode string, cacheHit bool) {
	if deps.Metrics != nil {
		deps.Metrics.RecordToolCall(tool, dur, err, errCode, cacheHit)
	}
}

// auditToolCallQuery is the metadata-aware variant for query tools.
//
// Privacy (decision f / DOC-VERIFY, hardened by #486): the literal query text
// is NEVER written to audit metadata, regardless of IncludeRequestBody(). When
// the auditor reports IncludeRequestBody()==true (AUDIT_INCLUDE_REQUEST_BODY),
// a SHA-256 hash of the query is recorded alongside the length, letting an
// operator correlate repeated/identical queries (e.g. for abuse or support
// investigation) without ever persisting the personal data a query may
// contain (names, health conditions, legal matters, ...). Since no query text
// reaches the audit sink under any configuration, audit logs need no
// datasubject registration for this data (#85) and AUDIT_INCLUDE_REQUEST_BODY
// carries no GDPR erasure gap. All metadata string values are additionally
// passed through audit.MaskSecrets so secrets never persist to the audit sink.
func auditToolCallQuery(ctx context.Context, deps Dependencies, toolName string, duration time.Duration, err error, errCode, query string, extra map[string]any) {
	if deps.Auditor == nil {
		return
	}
	event := audit.NewEvent("tool_call", auth.TenantIDFromContext(ctx), auth.UserIDFromContext(ctx))
	event.ToolName = toolName
	if rid := auth.RequestIDFromContext(ctx); rid != "" {
		event.RequestID = rid
	}
	event.Duration = duration.Milliseconds()
	event.Success = err == nil
	if errCode != "" {
		event.ErrorCode = errCode
	}

	meta := make(map[string]any, len(extra)+2)
	for k, v := range extra {
		if v == nil {
			continue // skip absent optional metadata
		}
		// A typed-nil map (e.g. a nil routing block) is not == nil through an
		// interface; drop it so audit metadata never carries an empty "routing".
		if m, ok := v.(map[string]any); ok && m == nil {
			continue
		}
		if s, ok := v.(string); ok {
			meta[k] = audit.MaskSecrets(s)
		} else {
			meta[k] = v
		}
	}
	if query != "" {
		meta["query_length"] = len(query)
		if deps.Auditor.IncludeRequestBody() {
			h := sha256.Sum256([]byte(query))
			meta["query_hash"] = hex.EncodeToString(h[:])
		}
	}
	if err != nil {
		meta["error"] = audit.MaskSecrets(err.Error())
	}
	if len(meta) > 0 {
		event.Metadata = meta
	}
	deps.Auditor.Log(event)

	// Recent-errors ring (#81): record a redacted sample on every error path so
	// diagnostics://errors/recent reflects live failures. The cause is redacted
	// inside the ring; kind is the errCode; provider/tier come from extra when
	// the caller supplied them. Tenant-scoped for the per-caller Resource view.
	if err != nil && deps.Metrics != nil {
		provider, _ := extra["provider"].(string)
		tier, _ := extra["tier"].(string)
		deps.Metrics.RecordError(metrics.ErrorRecord{
			Tool:     toolName,
			Kind:     errCode,
			Provider: provider,
			Tier:     tier,
			TenantID: auth.TenantIDFromContext(ctx),
			Cause:    err.Error(),
		})
	}

	// Aggregate per-tenant usage (#91) at the same chokepoint as audit/PodID.
	// Aggregate-only: counts + latency keyed by tenant_id, no query/content.
	// Anonymous (STDIO) tenant is ignored inside RecordTenantCall.
	if deps.Metrics != nil {
		provider, _ := extra["provider"].(string)
		cacheHit, _ := extra["cache_hit"].(bool)
		deps.Metrics.RecordTenantCall(auth.TenantIDFromContext(ctx), provider, duration, err != nil, cacheHit)
	}

	// Per-user analytics (#92): consent-gated profiling, distinct from the
	// aggregate tenant metrics above. Recorded ONLY when the feature is enabled
	// (non-Noop recorder) AND the user has consented to the "analytics" purpose.
	// The Noop recorder makes this a no-op when the feature is off.
	if deps.UserAnalytics != nil && deps.Consent != nil &&
		deps.Consent.HasConsent(ctx, consent.PurposeAnalytics) {
		deps.UserAnalytics.Record(ctx, auth.TenantIDFromContext(ctx), auth.UserIDFromContext(ctx), toolName)
	}
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: msg},
		},
		IsError: true,
	}
}

func rateLimitError(err error) *mcp.CallToolResult {
	seconds := 60
	provider := extractProviderName(err)
	return structuredError(
		fmt.Sprintf("Rate limited (%s). Wait 60 seconds and retry, or try a different provider.", provider),
		ToolError{
			Kind:              ErrKindRateLimit,
			Retryable:         true,
			RetryAfterSeconds: &seconds,
			SuggestedAction:   ActionRetryAfterDelay,
			Provider:          provider,
		},
	)
}

func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	// Typed sentinel checks first (fast, no string alloc). A breaker-open error
	// (#664) means the provider is already known-unavailable — usually because
	// repeated rate-limiting already tripped its circuit — so callers that gate
	// fallback/retry or errCode classification on "is this a rate limit" must
	// treat it the same as an explicit 429, not fall through to upstream_error.
	if errors.Is(err, circuit.ErrRateLimit) || errors.Is(err, circuit.ErrCircuitOpen) {
		return true
	}
	// A non-tripping error is typed by its provider, and its text can carry
	// upstream names (degoog engine ids) that would match the strings below.
	if errors.Is(err, circuit.ErrNonTripping) {
		return false
	}
	// Legacy string fallback for any provider not yet wrapped.
	s := err.Error()
	return strings.Contains(s, "rate limited") || strings.Contains(s, "429") || strings.Contains(s, "quota")
}

func isAuthError(err error) bool {
	if err == nil || errors.Is(err, circuit.ErrNonTripping) {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "401") || strings.Contains(s, "API key not valid") || strings.Contains(s, "unauthorized") || strings.Contains(s, "INVALID_ARGUMENT")
}

func upstreamErrorResponse(toolName string, err error) *mcp.CallToolResult {
	if isRateLimitError(err) {
		return rateLimitError(err)
	}
	provider := extractProviderName(err)
	// Upstream error strings occasionally echo back credentials embedded in a
	// request URL or an API response (e.g. ?key=AIza...). Mask before the text
	// reaches an LLM-facing result or any downstream audit log.
	detail := audit.MaskSecrets(err.Error())
	if isAuthError(err) {
		return structuredError(
			fmt.Sprintf("%s: authentication failed. Check API key in .env.example.", toolName),
			ToolError{
				Kind:            ErrKindAuth,
				Retryable:       false,
				SuggestedAction: ActionCheckAPIKey,
				Provider:        provider,
				Detail:          detail,
			},
		)
	}
	return structuredError(
		fmt.Sprintf("%s failed: %s. Try a different provider or report at %s", toolName, detail, issueURL),
		ToolError{
			Kind:            ErrKindUpstream,
			Retryable:       true,
			SuggestedAction: ActionTryDifferentProvider,
			Provider:        provider,
			Detail:          detail,
		},
	)
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: text},
		},
	}
}

func structuredResult(jsonBytes []byte) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(jsonBytes)},
		},
		StructuredContent: json.RawMessage(jsonBytes),
	}
}

// resolveProviderFor is resolveProvider for operations only some providers
// serve (images, news). An explicit provider that cannot serve op is an error,
// never a silent empty result. When no provider is named and the default
// cannot serve op, the first configured, healthy provider that can (in
// search.SupportedProviders order) is used instead; substituted names the
// default that was replaced, or is empty.
func resolveProviderFor(deps Dependencies, providerName string, op search.Operation) (p search.Provider, substituted string, errResult *mcp.CallToolResult) {
	p, errResult = resolveProvider(deps, providerName)
	if errResult != nil {
		return nil, "", errResult
	}
	if search.Supports(p, op) {
		return p, "", nil
	}
	if providerName != "" {
		return nil, "", unsupportedOperationResponse(deps, op, hintProviderName(p))
	}
	alts := healthyAlternatives(deps, p.Name(), op)
	if len(alts) == 0 {
		return nil, "", unsupportedOperationResponse(deps, op, hintProviderName(p))
	}
	best := alts[0]
	rank := func(name string) int {
		for i, n := range search.SupportedProviders {
			if n == name {
				return i
			}
		}
		return len(search.SupportedProviders)
	}
	for _, name := range alts[1:] {
		if rank(name) < rank(best) {
			best = name
		}
	}
	return deps.SearchProviders[best], p.Name(), nil
}

// substitutedProviderWarning tells the caller the default provider was swapped
// because it cannot serve the operation.
func substitutedProviderWarning(defaultName, used, what string) string {
	return fmt.Sprintf("The default provider %q does not support %s search; results come from %q.", defaultName, what, used)
}

// unsupportedOperationResponse is the structured error for an operation the
// asked provider cannot serve. provider is empty when the Router found no
// capable provider in its routing list.
func unsupportedOperationResponse(deps Dependencies, op search.Operation, provider string) *mcp.CallToolResult {
	err := &search.UnsupportedOperationError{Op: op, Provider: provider}
	alts := healthyAlternatives(deps, provider, op)
	te := ToolError{
		Kind:            ErrKindConfig,
		Retryable:       false,
		SuggestedAction: ActionTryDifferentProvider,
		Provider:        provider,
		Alternatives:    alts,
	}
	msg := err.Error() + "."
	if len(alts) > 0 {
		msg += " Configured providers that do: " + strings.Join(alts, ", ") + "."
	} else {
		te.SuggestedAction = ActionCheckAPIKey
		msg += " Configure one that does (see docs/PROVIDERS.md capability matrix), or check SEARCH_ROUTING."
	}
	return structuredError(msg, te)
}

// resolveProvider returns the search provider to use for a request.
// If providerName is empty, returns deps.Search (the configured default/router).
// If providerName is set, attempts to resolve it from the router.
// Returns (nil, errorResult) if the provider cannot be resolved.
func resolveProvider(deps Dependencies, providerName string) (search.Provider, *mcp.CallToolResult) {
	if providerName == "" {
		return deps.Search, nil
	}

	// Check if it's a known/supported provider name
	supported := false
	for _, name := range allSupportedProviders() {
		if name == providerName {
			supported = true
			break
		}
	}

	if !supported {
		return nil, structuredError(
			fmt.Sprintf("Unknown search provider %q. Supported providers: %s.",
				providerName, strings.Join(allSupportedProviders(), ", ")),
			ToolError{
				Kind:            ErrKindConfig,
				Retryable:       false,
				SuggestedAction: ActionTryDifferentProvider,
				Alternatives:    allSupportedProviders(),
			})
	}

	// Check if the default provider matches
	if deps.Search.Name() == providerName {
		return deps.Search, nil
	}

	// Check all available providers (any provider with credentials is instantiated)
	if p, ok := deps.SearchProviders[providerName]; ok {
		return p, nil
	}

	// Try the router if available (for backward compatibility)
	if router, ok := deps.Search.(*search.Router); ok {
		if p, found := router.ProviderByName(providerName); found {
			return p, nil
		}
	}

	return nil, structuredError(
		fmt.Sprintf("Search provider %q is not configured. %s. See .env.example.",
			providerName, providerSetupHint(providerName)),
		ToolError{
			Kind:            ErrKindConfig,
			Retryable:       false,
			SuggestedAction: ActionCheckAPIKey,
			Provider:        providerName,
		})
}

// providerSetupHint says what to set for a provider that is not configured.
// Providers that point at your own server need a URL, not a key.
func providerSetupHint(name string) string {
	switch name {
	case "degoog":
		return "Set DEGOOG_URL to your degoog instance"
	case "searxng":
		return "Set SEARXNG_URL to your SearXNG instance"
	}
	return "Set its API key, or its opt-in flag if it has one"
}

// resolvePatentSearcher returns a PatentSearcher for a given provider name.
// Checks the main provider, router, patent-only providers, and full providers
// that implement PatentSearcher (e.g. SearchAPI). Return contract mirrors
// resolveAcademicSearcher: (searcher, nil) on success; (nil, errorResult) for a
// known-but-unconfigured patent provider or a wholly unknown name; and
// (nil, nil) as a fall-through sentinel when the name is a valid *web* provider,
// signaling the caller to use web-search fallback instead.
func resolvePatentSearcher(deps Dependencies, providerName string) (search.PatentSearcher, *mcp.CallToolResult) {
	if providerName == "" {
		// Check if the main provider implements PatentSearcher
		if ps, ok := deps.Search.(search.PatentSearcher); ok {
			return ps, nil
		}
		return nil, nil
	}

	// Try router's patent provider lookup (covers both full and patent-only providers)
	if router, ok := deps.Search.(*search.Router); ok {
		if ps, found := router.PatentProviderByName(providerName); found {
			return ps, nil
		}
	}

	// Try direct patent providers
	if pp, ok := deps.PatentProviders[providerName]; ok {
		return pp, nil
	}

	// Check if the main provider matches the requested name and implements PatentSearcher
	// (single-provider mode: e.g. SEARCH_PROVIDER=searchapi without routing)
	if deps.Search.Name() == providerName {
		if ps, ok := deps.Search.(search.PatentSearcher); ok {
			return ps, nil
		}
	}

	// Check if it's a known patent provider that's not configured
	for _, name := range search.SupportedPatentProviders {
		if name == providerName {
			envHint := patentProviderEnvHint(providerName)
			return nil, structuredError(
				fmt.Sprintf("Patent provider %q is not configured. %s", providerName, envHint),
				ToolError{
					Kind:            ErrKindConfig,
					Retryable:       false,
					SuggestedAction: ActionCheckAPIKey,
					Provider:        providerName,
				})
		}
	}

	// Check if it's a known web search provider (valid for fallback)
	for _, name := range search.SupportedProviders {
		if name == providerName {
			return nil, nil
		}
	}

	// Completely unknown provider — return error with full list
	return nil, structuredError(
		fmt.Sprintf("Unknown patent provider %q. Supported providers: %s.",
			providerName, strings.Join(allSupportedProviders(), ", ")),
		ToolError{
			Kind:            ErrKindConfig,
			Retryable:       false,
			SuggestedAction: ActionTryDifferentProvider,
			Alternatives:    allSupportedProviders(),
		})
}

func allSupportedProviders() []string {
	seen := make(map[string]bool)
	var all []string
	for _, lists := range [][]string{
		search.SupportedProviders,
		search.SupportedPatentProviders,
		search.SupportedAcademicProviders,
		search.SupportedLocalProviders,
		search.SupportedContextProviders,
	} {
		for _, name := range lists {
			if !seen[name] {
				seen[name] = true
				all = append(all, name)
			}
		}
	}
	return all
}

func patentProviderEnvHint(name string) string {
	switch name {
	case "epo":
		return "Set EPO_OPS_CONSUMER_KEY and EPO_OPS_CONSUMER_SECRET."
	case "lens":
		return "Set LENS_API_TOKEN."
	case "uspto":
		return "Set USPTO_API_KEY."
	case "searchapi":
		return "Set SEARCHAPI_API_KEY."
	default:
		return ""
	}
}
