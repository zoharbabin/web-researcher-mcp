package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/cache"
	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

// unconfiguredProviderError builds the structured config error a
// structured-domain tool returns when none of its providers are configured
// (e.g. no EDGAR_CONTACT_EMAIL for filing_search). Shared by every
// structured-domain tool (filing_search, legal_search, econ_search,
// clinical_search, awesome_list_search, local_search, monarch_search,
// citation_graph).
func unconfiguredProviderError(tool string, supported []string) *mcp.CallToolResult {
	return structuredError(
		fmt.Sprintf("No provider is configured for %s. Configure one of: %s. See docs/API_SETUP.md.", tool, strings.Join(supported, ", ")),
		ToolError{Kind: ErrKindConfig, Retryable: false, SuggestedAction: ActionCheckAPIKey, Alternatives: supported})
}

// ErrorKind classifies tool errors for programmatic handling by LLM clients.
type ErrorKind string

const (
	ErrKindRateLimit          ErrorKind = "rate_limited"
	ErrKindAuth               ErrorKind = "auth_required"
	ErrKindBlocked            ErrorKind = "blocked"
	ErrKindNetwork            ErrorKind = "network"
	ErrKindContentEmpty       ErrorKind = "content_empty"
	ErrKindNotFound           ErrorKind = "not_found"
	ErrKindBrowserUnavailable ErrorKind = "browser_unavailable"
	ErrKindValidation         ErrorKind = "validation"
	ErrKindUpstream           ErrorKind = "upstream_unavailable"
	ErrKindConfig             ErrorKind = "config"
	ErrKindSessionNotFound    ErrorKind = "session_not_found"
)

// SuggestedAction tells the LLM what recovery strategy to consider.
type SuggestedAction string

const (
	ActionRetryAfterDelay      SuggestedAction = "retry_after_delay"
	ActionTryDifferentProvider SuggestedAction = "try_different_provider"
	ActionCheckAPIKey          SuggestedAction = "check_api_key"
	ActionBroadenQuery         SuggestedAction = "broaden_query"
	ActionInformUser           SuggestedAction = "inform_user"
	ActionReportBug            SuggestedAction = "report_bug"
)

// ToolError is the structured error metadata embedded in error responses.
type ToolError struct {
	Kind              ErrorKind       `json:"kind"`
	Retryable         bool            `json:"retryable"`
	RetryAfterSeconds *int            `json:"retryAfterSeconds,omitempty"`
	SuggestedAction   SuggestedAction `json:"suggestedAction"`
	Provider          string          `json:"provider,omitempty"`
	Alternatives      []string        `json:"alternatives,omitempty"`
	Detail            string          `json:"detail,omitempty"`
	RecoveryHint      *RecoveryHint   `json:"recoveryHint,omitempty"`
}

// RecoveryHint carries machine-readable guidance for recovering from a
// session_not_found error so the client can decide to resume or restart
// without the server retaining the lost session's data. Emitted when a
// multi-pod HTTP deployment routes a follow-up step to a pod that does not
// hold the (in-memory) session.
type RecoveryHint struct {
	// LastKnownStep is the last step the caller believed it completed.
	LastKnownStep int `json:"lastKnownStep"`
	// CanResume is false when no session state survives (the client should
	// restart at step 1); true would indicate resumable state is available.
	CanResume bool `json:"canResume"`
}

// sessionNotFoundError builds the structured session_not_found result with a
// recovery hint derived from the typed session.SessionNotFoundError.
func sessionNotFoundError(lastKnownStep int) *mcp.CallToolResult {
	return structuredError(
		"This research session is not available on this instance. It may have expired (sessions last 4 hours), or in a multi-instance deployment your request reached a different server than the one holding it. Start a new session with stepNumber=1 (omit sessionId), or recover with get_research_session.",
		ToolError{
			Kind:            ErrKindSessionNotFound,
			Retryable:       false,
			SuggestedAction: ActionInformUser,
			RecoveryHint: &RecoveryHint{
				LastKnownStep: lastKnownStep,
				CanResume:     false,
			},
		},
	)
}

// structuredError returns an MCP error result with dual-format content:
// line 1 is a natural-language message for LLMs, followed by a JSON block
// with machine-readable error metadata for programmatic handling.
func structuredError(msg string, te ToolError) *mcp.CallToolResult {
	jsonBytes, _ := json.Marshal(map[string]any{"error": te})
	text := msg + "\n\n" + string(jsonBytes)
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: text},
		},
		IsError: true,
	}
}

// mapScrapeErrorKind converts scraper.ErrorKind to the tool-level ErrorKind.
func mapScrapeErrorKind(k scraper.ErrorKind) ErrorKind {
	switch k {
	case scraper.ErrNetwork:
		return ErrKindNetwork
	case scraper.ErrBlocked:
		return ErrKindBlocked
	case scraper.ErrBrowser:
		return ErrKindBrowserUnavailable
	case scraper.ErrContent:
		return ErrKindContentEmpty
	case scraper.ErrNotFound:
		return ErrKindNotFound
	case scraper.ErrAuth:
		return ErrKindAuth
	case scraper.ErrRateLimit:
		return ErrKindRateLimit
	case scraper.ErrValidation:
		return ErrKindValidation
	default:
		return ErrKindUpstream
	}
}

// scrapeErrorToToolError builds a structured ToolError from a ScrapeError.
func scrapeErrorToToolError(se *scraper.ScrapeError) ToolError {
	te := ToolError{
		Kind: mapScrapeErrorKind(se.Kind),
	}
	switch se.Kind {
	case scraper.ErrValidation:
		// Permanent client/security rejection (bad scheme, empty host, SSRF /
		// private-IP / blocked-hostname denial). Never retryable; the caller
		// must change the URL, not retry or file a bug.
		te.Retryable = false
		te.SuggestedAction = ActionInformUser
	case scraper.ErrRateLimit:
		te.Retryable = true
		seconds := 60
		te.RetryAfterSeconds = &seconds
		te.SuggestedAction = ActionRetryAfterDelay
	case scraper.ErrBlocked:
		// A bot/JS-wall or 403 is the remote site refusing us — not a server bug.
		// Retrying the same URL rarely helps, so guide the caller to a different
		// source rather than to a bug report or an immediate retry.
		te.Retryable = false
		te.SuggestedAction = ActionInformUser
	case scraper.ErrBrowser:
		te.Retryable = false
		te.SuggestedAction = ActionReportBug
		if errors.Is(se, chrome.ErrDownloading) {
			seconds := 60
			te.Retryable, te.RetryAfterSeconds, te.SuggestedAction = true, &seconds, ActionRetryAfterDelay
		}
	case scraper.ErrContent:
		te.Retryable = true
		te.SuggestedAction = ActionReportBug
	case scraper.ErrNotFound:
		// A definite 404/410, or a DNS NXDOMAIN ("no such host") — a dead link or
		// nonexistent domain, not a transient fault. The user must fix the URL;
		// never retry, never file a bug.
		te.Retryable = false
		te.SuggestedAction = ActionInformUser
	case scraper.ErrAuth:
		te.Retryable = false
		te.SuggestedAction = ActionInformUser
	case scraper.ErrNetwork:
		te.Retryable = true
		te.SuggestedAction = ActionRetryAfterDelay
		seconds := 5
		te.RetryAfterSeconds = &seconds
	}
	// Scrape messages can include the target URL with embedded credentials;
	// mask before the detail reaches an LLM-facing result.
	te.Detail = audit.MaskSecrets(se.Message)
	return te
}

// extractProviderName attempts to extract the provider name from an error string.
//
// #656: the prefix list must cover every "providername: ..." error prefix any
// internal/search/*.go provider actually wraps its errors with (verified by
// grepping fmt.Errorf("<name>: ...") across that package), not just the
// providers a given tool call site happens to exercise most often — a gap here
// silently drops ToolError.Provider for whichever provider was missed
// (semanticscholar was the reported case; the rest were audited in the same
// pass so this doesn't reoccur one entry at a time).
//
// "degoog:" comes first: a degoog error lists operator-installed engine ids
// (which can be named "reddit" or "core"), and the first matching entry wins.
var providerErrorPrefixes = []string{
	"degoog:", "google:", "brave:", "serper:", "searxng:", "searchapi:", "lens:", "uspto:", "epo:", "openalex:", "crossref:", "ecosystems:",
	"semanticscholar:", "scholarapi:", "pubmed:", "core:", "exa:", "duckduckgo:", "tavily:", "hackernews:", "reddit:", "bluesky:", "github:", "xquik:", "monid:",
	"courtlistener:", "edgar:", "fred:", "eurostat:", "oecd:", "worldbank:", "monarch:",
	"clinicaltrials:", "unpaywall:", "wikidata:", "wayback:", "crt.sh:", "doi-handle:", "doi.org:",
}

func extractProviderName(err error) string {
	s := err.Error()
	for _, prefix := range providerErrorPrefixes {
		idx := strings.Index(s, prefix)
		if idx < 0 {
			continue
		}
		// A bare substring match lets a short prefix like "core:" match inside
		// an unrelated word (e.g. "score: too low: ..."). Require the match to
		// start at a word boundary: either the very start of the string, or
		// preceded by a non-alphanumeric byte (space, ';', ':', etc.) — the
		// separators every real provider-error wrapping in this codebase uses
		// (fmt.Errorf("%s: %w", name, err), or "%s: %w; %s: %w" for two).
		if idx == 0 || !isWordByte(s[idx-1]) {
			return prefix[:len(prefix)-1]
		}
	}
	return ""
}

// isWordByte reports whether b is an ASCII letter or digit — used by
// extractProviderName to require a word boundary before a provider prefix.
func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// FailureInfo is returned in partial-success compound tool results.
type FailureInfo struct {
	URL             string          `json:"url"`
	Kind            string          `json:"kind,omitempty"`
	Reason          string          `json:"reason"`
	Retryable       bool            `json:"retryable"`
	SuggestedAction SuggestedAction `json:"suggestedAction,omitempty"`
}

// failureFromScrapeError builds a FailureInfo from a scrape error.
func failureFromScrapeError(url string, err error) FailureInfo {
	f := FailureInfo{URL: url, Reason: audit.MaskSecrets(err.Error())}
	var se *scraper.ScrapeError
	if ok := isAsScrapeError(err, &se); ok {
		f.Kind = string(mapScrapeErrorKind(se.Kind))
		te := scrapeErrorToToolError(se)
		f.Retryable = te.Retryable
		f.SuggestedAction = te.SuggestedAction
	}
	return f
}

func isAsScrapeError(err error, target **scraper.ScrapeError) bool {
	if se, ok := err.(*scraper.ScrapeError); ok {
		*target = se
		return true
	}
	return false
}

// ZeroResultHints provides context when a search returns no results.
type ZeroResultHints struct {
	Reason             string            `json:"reason"`
	ProvidersAttempted []string          `json:"providersAttempted,omitempty"`
	FiltersApplied     map[string]string `json:"filtersApplied,omitempty"`
	SuggestedActions   []HintAction      `json:"suggestedActions,omitempty"`
	EpistemicWarning   string            `json:"epistemicWarning,omitempty"`
}

// HintAction is a suggested recovery action for zero-result or failed queries.
type HintAction struct {
	Action    string `json:"action"`
	Detail    string `json:"detail,omitempty"`
	Parameter string `json:"parameter,omitempty"`
	Value     string `json:"value,omitempty"`
}

// epistemicZeroResultWarning is the single, fixed reminder (#357) surfaced on
// every ZeroResultHints across all zero-result-hint call sites: zero results
// do not confirm absence, so callers must never assert non-existence from an
// empty result set. Defined once here so every construction of
// ZeroResultHints is byte-identical — see TestBuildZeroResultHints_EpistemicWarning.
const epistemicZeroResultWarning = "Zero results do not confirm absence. The queried fact may exist and be unreachable by the current query or provider. Do not assert non-existence from this result."

// buildZeroResultHints constructs hints explaining why a search returned
// nothing. requiredKeys (optional, #537) names params in the map that are
// mandatory for the tool call — e.g. monarch_search's operation — so they are
// still surfaced in filtersApplied for context but never suggested as a
// remove_filter action, since removing a required param isn't a valid
// recovery step.
func buildZeroResultHints(provider string, params map[string]string, alternatives []string, requiredKeys ...string) *ZeroResultHints {
	hints := &ZeroResultHints{
		Reason:           "no_match",
		EpistemicWarning: epistemicZeroResultWarning,
	}
	if provider != "" {
		hints.ProvidersAttempted = []string{provider}
	}

	required := make(map[string]bool, len(requiredKeys))
	for _, k := range requiredKeys {
		required[k] = true
	}

	if len(params) > 0 {
		hints.FiltersApplied = params
		hints.Reason = "filters_too_restrictive"
		for k := range params {
			if required[k] {
				continue
			}
			hints.SuggestedActions = append(hints.SuggestedActions, HintAction{
				Action:    "remove_filter",
				Parameter: k,
				Detail:    fmt.Sprintf("Remove %s filter to broaden results", k),
			})
			if len(hints.SuggestedActions) >= 3 {
				break
			}
		}
	}

	if len(alternatives) > 0 && len(hints.SuggestedActions) < 3 {
		hints.SuggestedActions = append(hints.SuggestedActions, HintAction{
			Action: "try_different_provider",
			Value:  alternatives[0],
			Detail: "Try a different search provider",
		})
	}

	return hints
}

// hintProviderName maps a resolved provider's Name() to the value used in
// zero-result hints. The multi-provider Router reports the literal "router",
// which a caller cannot select as a provider; surface "" for it so hints omit
// ProvidersAttempted rather than leaking an unusable internal name. A concrete
// single provider passes through unchanged.
func hintProviderName(p search.Provider) string {
	if p == nil || p.Name() == "router" {
		return ""
	}
	return p.Name()
}

// healthyAlternatives returns up to a few configured, healthy provider names to
// suggest when a search returns nothing — EXCLUDING the provider that was just
// used. It honors the roadmap rule "do NOT suggest providers that aren't
// configured or healthy": only providers present in deps.SearchProviders are
// considered, and when the default provider is the Router its open-circuit
// providers are filtered out. Providers that cannot serve op are skipped too.
// Returns nil when there is no better alternative.
func healthyAlternatives(deps Dependencies, used string, op search.Operation) []string {
	if len(deps.SearchProviders) == 0 {
		return nil
	}
	router, hasRouter := deps.Search.(*search.Router)
	alts := make([]string, 0, len(deps.SearchProviders))
	for name, p := range deps.SearchProviders {
		if name == used || !search.Supports(p, op) {
			continue
		}
		if hasRouter && !router.IsHealthy(name) {
			continue
		}
		alts = append(alts, name)
	}
	if len(alts) == 0 {
		return nil
	}
	// Deterministic order (map iteration is randomized) so hints are stable
	// across identical calls — consistency/idempotency.
	sort.Strings(alts)
	return alts
}

// buildWebHints constructs zero-result hints for web_search, reusing the shared
// buildZeroResultHints machinery (issue #100). Filters (site, lens, time_range,
// country, language, exact/exclude terms) populate filtersApplied so the LLM
// can see which constraints may have eliminated all results; alternatives are
// configured + healthy providers only.
func buildWebHints(input webSearchInput, provider string, alternatives []string) *ZeroResultHints {
	filters := map[string]string{}
	if input.Site != "" {
		filters["site"] = input.Site
	}
	if len(input.Sites) > 0 {
		filters["sites"] = strings.Join(input.Sites, ",")
	}
	if input.Lens != "" {
		filters["lens"] = input.Lens
	}
	if input.TimeRange != "" {
		filters["time_range"] = input.TimeRange
	}
	if input.Country != "" {
		filters["country"] = input.Country
	}
	if input.Language != "" {
		filters["language"] = input.Language
	}
	if input.ExactTerms != "" {
		filters["exact_terms"] = input.ExactTerms
	}
	if input.ExcludeTerms != "" {
		filters["exclude_terms"] = input.ExcludeTerms
	}
	return buildZeroResultHints(provider, filters, alternatives)
}

// buildNewsHints constructs zero-result hints for news_search (issue #100),
// reusing buildZeroResultHints. The default freshness window (week) is the most
// common reason news returns nothing, so it is always surfaced as a filter.
func buildNewsHints(input newsSearchInput, freshness, provider string, alternatives []string) *ZeroResultHints {
	filters := map[string]string{}
	if freshness != "" {
		filters["freshness"] = freshness
	}
	if input.NewsSource != "" {
		filters["news_source"] = input.NewsSource
	}
	return buildZeroResultHints(provider, filters, alternatives)
}

// cachedResultWithMeta returns a structured result with cache freshness metadata in _meta.
func cachedResultWithMeta(data []byte, meta *cache.EntryMeta) *mcp.CallToolResult {
	return withCacheMeta(structuredResult(data), meta)
}

// withCacheMeta attaches cache-freshness _meta to an already-built result (inline
// or a resource_link), so the large-payload link path (#181) keeps the same
// cached/ageSeconds/freshness provenance a cached inline body carries. Operates
// on .Meta only — the result's content shape is untouched.
func withCacheMeta(result *mcp.CallToolResult, meta *cache.EntryMeta) *mcp.CallToolResult {
	if result == nil {
		return result
	}
	if meta != nil {
		result.Meta = mcp.Meta{
			"cached":        true,
			"ageSeconds":    meta.AgeSeconds(),
			"maxAgeSeconds": meta.MaxAgeSeconds(),
			"freshness":     meta.Freshness(),
		}
	} else {
		result.Meta = mcp.Meta{"cached": true}
	}
	return result
}

// freshResult returns a structured result marked as freshly fetched.
func freshResult(data []byte, ttl time.Duration) *mcp.CallToolResult {
	result := &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(data)},
		},
		StructuredContent: json.RawMessage(data),
	}
	result.Meta = mcp.Meta{
		"cached":        false,
		"ageSeconds":    0,
		"maxAgeSeconds": int(ttl.Seconds()),
		"freshness":     "fresh",
	}
	return result
}

// routingMeta builds the operator-facing `_meta.routing` block from a Router
// decision and the per-call latency (issue #58). It is debug/operator data —
// client-app visible via `_meta`, never fed to the model (sibling to content)
// and never written into the result body. The disclosure boundary is the
// provider NAME: no upstream URLs, credentials, or breaker counts appear.
//
// Returns nil (→ no routing block emitted) when there is nothing to observe:
// a single-provider / no-routing deployment whose decision named no attempts.
// On a cache hit the caller passes cacheHit=true and an empty decision, so the
// block reports only `cache_hit:true, latency_ms` and omits provider
// attribution — the cached blob's provenance is not this call's routing
// (OpenRouter strips routing traces on cache hits for the same reason).
func routingMeta(d search.RoutingDecision, latency time.Duration, cacheHit bool) map[string]any {
	if cacheHit {
		return map[string]any{
			"cache_hit":  true,
			"latency_ms": latency.Milliseconds(),
		}
	}
	if d.ProviderUsed == "" && len(d.Attempted) == 0 {
		return nil // non-routed / nothing observed
	}
	m := map[string]any{
		"cache_hit":  false,
		"latency_ms": latency.Milliseconds(),
	}
	if d.ProviderUsed != "" {
		m["provider_used"] = d.ProviderUsed
	}
	if len(d.Attempted) > 0 {
		m["providers_attempted"] = d.Attempted
	}
	if d.Fallback {
		m["fallback"] = true
		if d.FallbackReason != "" {
			m["fallback_reason"] = d.FallbackReason
		}
	}
	return m
}

// withMoreResults merges a provider's `more_results_available` pagination
// signal (F8, Brave's query.more_results_available) into the result's `_meta`
// when the provider reported it. ok=false (no provider emitted the flag) leaves
// the result untouched, so the key appears only when it is meaningful — a
// deep-research caller can advance `offset` while this is true and stop when it
// flips false. It is sibling-to-content provenance, never written to the body.
func withMoreResults(result *mcp.CallToolResult, val, ok bool) *mcp.CallToolResult {
	if result == nil || !ok {
		return result
	}
	if result.Meta == nil {
		result.Meta = mcp.Meta{}
	}
	result.Meta["more_results_available"] = val
	return result
}

// withRequestedNumResults stamps the originally requested num_results onto the
// response BODY (not _meta — a caller relying on a specific count needs this
// in model-visible content, not operator-only metadata) when the tool-boundary
// clamp (maxNumResults, ASI06 defense-in-depth) reduced it below what was asked
// for (#624). Applies uniformly to cached and freshly fetched results since
// both share the structuredResult() body shape (TextContent JSON with a
// matching StructuredContent). A nil result, or a result whose content isn't
// the expected single TextContent JSON body, is returned unchanged.
func withRequestedNumResults(result *mcp.CallToolResult, requested int) *mcp.CallToolResult {
	if result == nil || len(result.Content) == 0 {
		return result
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return result
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(text.Text), &body); err != nil {
		return result
	}
	body["requestedNumResults"] = requested
	out, err := json.Marshal(body)
	if err != nil {
		return result
	}
	result.Content[0] = &mcp.TextContent{Text: string(out)}
	result.StructuredContent = json.RawMessage(out)
	return result
}

// withRoutingMeta merges a routing block into an existing result's `_meta`,
// preserving any cache-freshness keys already present (it never clobbers the
// cache block). A nil routing block leaves the result untouched. The merged
// shape is `_meta: { cached, freshness, …, routing: {…} }` so the cache and
// routing operator channels coexist (issue #58 acceptance: "merge, don't
// overwrite"). Returns the same result for call-site chaining.
func withRoutingMeta(result *mcp.CallToolResult, routing map[string]any) *mcp.CallToolResult {
	if result == nil || routing == nil {
		return result
	}
	if result.Meta == nil {
		result.Meta = mcp.Meta{}
	}
	result.Meta["routing"] = routing
	return result
}
