package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/content"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
)

type searchAndScrapeInput struct {
	Query              string `json:"query" jsonschema:"Research question or topic; natural language or keywords.,required"`
	NumResults         int    `json:"num_results,omitempty" jsonschema:"Readable sources to deliver (1-10, default 3). 3 extra are searched; failed pages are replaced by the next result."`
	IncludeSources     *bool  `json:"include_sources,omitempty" jsonschema:"Include per-source content and scores (default true); false shrinks the response."`
	Deduplicate        *bool  `json:"deduplicate,omitempty" jsonschema:"Remove duplicate paragraphs across sources (default true)."`
	MaxLengthPerSource int    `json:"max_length_per_source,omitempty" jsonschema:"Max content bytes extracted per source (default: 50000)."`
	TotalMaxLength     int    `json:"total_max_length,omitempty" jsonschema:"Max total bytes for combined output (default: 300000). Reduce for faster, more concise results."`
	FilterByQuery      *bool  `json:"filter_by_query,omitempty" jsonschema:"Drop low-relevance sources. Default false, except true when claim is set (an irrelevant source's claimSignal is a false positive). Pass explicitly to override."`
	Provider           string `json:"provider,omitempty" jsonschema:"Force a specific search provider. Omit to use configured default."`
	SessionID          string `json:"sessionId,omitempty" jsonschema:"Link to a sequential_search session; scraped sources are recorded there."`
	Claim              string `json:"claim,omitempty" jsonschema:"Claim to evaluate against each source. Each source gains keySentences and a claimSignal (strongest). Evidence only; you decide supports/contradicts."`
}

func registerSearchAndScrape(srv *mcp.Server, deps Dependencies) {
	inputSchema := mustSchemaFor[searchAndScrapeInput]()
	inputSchema.Properties["provider"].Enum = webProviderEnum()
	addTool(srv, &mcp.Tool{
		Name:         "search_and_scrape",
		Description:  "Search the web and read the full content of the top results in one step: merges sources, removes duplicates, scores each for quality and relevance. Returns status (complete/partial/failed) and per-source scores. Failed pages are listed in scrapeFailures (kind, retryable, suggestedAction) and replaced by the next result (up to 3 extra), so status is complete when num_results readable sources came back. Prefer this over web_search followed by many scrape_page calls when you need the text of several results. Use web_search for links only, scrape_page for one known URL.",
		Annotations:  readOnlyAnnotations(true, true),
		InputSchema:  inputSchema,
		OutputSchema: searchAndScrapeOutputSchema,
	}, func(ctx context.Context, req *mcp.CallToolRequest, input searchAndScrapeInput) (*mcp.CallToolResult, any, error) {
		start := time.Now()

		input.Query = strings.TrimSpace(input.Query)
		if input.Query == "" {
			return toolError("query is required"), nil, nil
		}

		numResults := input.NumResults
		if numResults <= 0 {
			numResults = 3
		}
		if numResults > maxNumResults {
			numResults = maxNumResults // clamp fan-out to the documented ceiling (ASI06)
		}
		includeSources := input.IncludeSources == nil || *input.IncludeSources
		deduplicate := input.Deduplicate == nil || *input.Deduplicate
		// #640: filter_by_query defaults to true when a claim is supplied — a
		// claim call wants evidence about one specific statement, not general
		// search breadth, so an off-topic source's spurious claimSignal is a
		// false positive rather than a useful extra source.
		filterByQuery := input.Claim != ""
		if input.FilterByQuery != nil {
			filterByQuery = *input.FilterByQuery
		}
		maxLenPerSource := input.MaxLengthPerSource
		if maxLenPerSource <= 0 {
			maxLenPerSource = 50000
		}
		totalMaxLen := input.TotalMaxLength
		if totalMaxLen <= 0 {
			totalMaxLen = 300000
		}

		provider, errResult := resolveProvider(deps, input.Provider)
		if errResult != nil {
			return errResult, nil, nil
		}

		// Progress: one step for the search plus one per page in the first
		// scrape wave. Silent unless the client sent a progressToken. Refill
		// pages after a failure add no steps.
		prog := newProgress(ctx, req, numResults+1)
		defer prog.Close()
		ctx = withProgress(ctx, prog)

		// Brave LLM Context fast-path (#257): when the resolved provider implements
		// ContextSearcher, attempt server-side context assembly first. A single API
		// call replaces N page scrapes and returns provenance-rich snippets.
		// Falls through to normal search + scrape on any error or empty result.
		if ctxSearcher, ok := provider.(search.ContextSearcher); ok {
			ctxResult, ctxErr := ctxSearcher.Context(ctx, search.ContextParams{
				Query:         input.Query,
				MaxTokens:     8192,
				ThresholdMode: "balanced",
			})
			if ctxErr == nil && ctxResult != nil && ctxResult.Context != "" {
				sources := make([]sourceOutput, 0, len(ctxResult.Snippets))
				for _, sn := range ctxResult.Snippets {
					src := sourceOutput{
						URL:         sn.URL,
						Title:       sn.Title,
						Content:     sn.Text,
						ContentType: "text/plain",
						Trust:       untrustedContentTrust,
					}
					if input.Claim != "" {
						if ev := content.ExtractClaimEvidence(sn.Text, input.Claim); len(ev.KeySentences) > 0 {
							src.ClaimSignal = ev.Signal
							src.KeySentences = ev.KeySentences
						}
					}
					sources = append(sources, src)
				}

				combined := ctxResult.Context
				if totalMaxLen > 0 {
					combined = content.CutAt(combined, totalMaxLen)
				}

				output := map[string]any{
					"query":           input.Query,
					"status":          "complete",
					"combinedContent": combined,
					"trust":           untrustedContentTrust,
					"_contextSource":  ctxResult.Source,
					"summary": map[string]any{
						"urlsSearched":     len(ctxResult.Snippets),
						"urlsScraped":      len(ctxResult.Snippets),
						"urlsFailed":       0,
						"sparseSources":    0, // server-assembled context, not a per-source scrape; nothing to flag
						"processingTimeMs": int(time.Since(start).Milliseconds()),
					},
					"sizeMetadata": map[string]any{
						"totalLength":     len(combined),
						"estimatedTokens": content.EstimateTokens(combined),
						"sizeCategory":    content.SizeCategory(len(combined)),
					},
				}
				if includeSources {
					output["sources"] = sources
				}

				jsonBytes, _ := json.Marshal(output)
				deps.Metrics.RecordToolCall("search_and_scrape", time.Since(start), nil, "", false)
				auditToolCallQuery(ctx, deps, "search_and_scrape", time.Since(start), nil, "", input.Query,
					map[string]any{"context_source": ctxResult.Source, "snippets": len(ctxResult.Snippets)})

				if input.SessionID != "" {
					trackSources(ctx, deps, input.SessionID, sourceOutputsToSources(sources))
				}

				summary := fmt.Sprintf("search_and_scrape (LLM context) results for %q — %d snippets, %s combined content",
					input.Query, len(ctxResult.Snippets), humanBytes(len(combined)))
				// sourceCount/status (#508): surfaced on the inline summary itself so a
				// caller can judge whether the linked artifact is worth a follow-up read
				// without one. Mirrors the always-"complete" status already set above.
				extra := map[string]any{"sourceCount": len(sources), "status": "complete"}
				return largeResultOrInlineWithFields(ctx, deps, jsonBytes, summary, extra), nil, nil
			}
			// ctxErr != nil or empty result: fall through to normal search + scrape.
		}

		traceCtx, trace := search.NewRoutingTrace(ctx)
		searchResults, err := provider.Web(traceCtx, search.WebSearchParams{
			Query:      input.Query,
			NumResults: numResults + refillExtra,
		})
		if err != nil {
			errCode := "upstream_error"
			if isRateLimitError(err) {
				errCode = "rate_limited"
			}
			deps.Metrics.RecordToolCall("search_and_scrape", time.Since(start), err, errCode, false)
			auditToolCallQuery(ctx, deps, "search_and_scrape", time.Since(start), err, errCode, input.Query, nil)
			return upstreamErrorResponse("search", err), nil, nil
		}
		prog.Step(fmt.Sprintf("search returned %d results", len(searchResults)))
		// Routing decision describes the discovery search only (the scrape stage
		// fetches user/result URLs directly, not through the Router).
		decision := trace.Decision()
		rt := routingMeta(decision, time.Since(start), false)

		if len(searchResults) == 0 {
			// Mirror the main success-path shape so callers can treat every
			// search_and_scrape success uniformly — status/trust to key off,
			// and the same summary/sizeMetadata blocks (all zero here).
			output := map[string]any{
				"query":           input.Query,
				"status":          "complete",
				"sources":         []any{},
				"combinedContent": "",
				"trust":           untrustedContentTrust,
				"summary": map[string]any{
					"urlsSearched":     0,
					"urlsScraped":      0,
					"urlsFailed":       0,
					"urlsReplaced":     0,
					"sparseSources":    0,
					"processingTimeMs": int(time.Since(start).Milliseconds()),
				},
				"sizeMetadata": map[string]any{
					"totalLength":     0,
					"estimatedTokens": 0,
					"sizeCategory":    content.SizeCategory(0),
				},
				"hints": buildZeroResultHints(hintProviderName(provider), nil, nil),
			}
			jsonBytes, _ := json.Marshal(output)
			// Record metrics + audit like every other success path, so
			// zero-result calls still appear in monitoring and audit trails.
			deps.Metrics.RecordToolCall("search_and_scrape", time.Since(start), nil, "", false)
			auditToolCallQuery(ctx, deps, "search_and_scrape", time.Since(start), nil, "", input.Query, map[string]any{"urls_scraped": 0, "routing": rt})
			return withRoutingMeta(structuredResult(jsonBytes), rt), nil, nil
		}

		candidates := scrapeCandidates(searchResults, numResults+refillExtra)
		// What a public search engine returns may not lead into an internal
		// site (ALLOW_PRIVATE_HOSTS). A search engine on a listed host may: that
		// is how an internal site is searched.
		scrapeCtx := ctx
		if !searchOnListedHost(provider, decision.ProviderUsed) {
			scrapeCtx = scraper.FoundElsewhere(ctx)
		}
		results, replaced := scrapeWithRefill(scrapeCtx, deps, candidates, numResults, maxLenPerSource)
		sources, combinedParts, scraped, sparseSources, structuredFailures := buildSourcesStructured(results, input.Query, input.Claim, filterByQuery)
		combined, includedLens := assembleCombined(combinedParts, deduplicate, totalMaxLen)
		dominanceWarning := lowQualityDominanceWarning(sources, includedLens, 0.4)

		// #900: complete once num_results readable pages came back, even if some
		// attempts failed and were replaced. A short search only needs every
		// result it returned. filter_by_query drops do not count against it.
		// candidates is non-empty here, so scraped == 0 means every attempt failed.
		status := "complete"
		switch {
		case scraped == 0:
			status = "failed"
		case scraped < min(numResults, len(candidates)):
			status = "partial"
		}

		output := map[string]any{
			"query":           input.Query,
			"status":          status,
			"combinedContent": combined,
			// Boundary marker for combinedContent + every source: this is
			// external page text, untrusted (treat as data, not instructions).
			"trust": untrustedContentTrust,
			"summary": map[string]any{
				"urlsSearched":     len(searchResults),
				"urlsScraped":      scraped,
				"urlsFailed":       len(structuredFailures),
				"urlsReplaced":     replaced,
				"sparseSources":    sparseSources,
				"processingTimeMs": int(time.Since(start).Milliseconds()),
			},
			"sizeMetadata": map[string]any{
				"totalLength":     len(combined),
				"estimatedTokens": content.EstimateTokens(combined),
				"sizeCategory":    content.SizeCategory(len(combined)),
			},
		}
		if dominanceWarning != "" {
			output["qualityDominanceWarning"] = dominanceWarning
		}

		if len(structuredFailures) > 0 {
			output["scrapeFailures"] = structuredFailures
			if status == "failed" {
				output["note"] = fmt.Sprintf(
					"All %d pages failed. Install Chrome (set CHROME_PATH) for JS sites, or report at %s",
					len(structuredFailures), issueURL)
			}
		}

		if includeSources {
			output["sources"] = sources
		}

		// One hint for the batch, naming the first flagged site. Each flagged
		// source carries its own paywallSuspected. These reads are anonymous, so
		// the hint is the missing-login one.
		for _, src := range sources {
			if !src.PaywallSuspected {
				continue
			}
			if hint := paywallHintForKind(deps, "", src.URL); hint != "" {
				output["loginHint"] = hint
			}
			break
		}

		// Additive, content-only enrichments. Both derive purely from the
		// already-computed quality scores (no extra pass, no model call, no user
		// behavior). Recommendations are advisory and never re-rank `sources`;
		// components are mcp-auto-formatted (deterministic, no LLM) renderables that never replace raw data.
		scored := scoredSourcesFrom(sources)
		if deps.Features.SourceRecommendations {
			if recs := content.RecommendSources(scored, 3); recs != nil {
				output["recommendations"] = recs
			}
		}
		if deps.Features.GenerativeUI {
			if comps := content.BuildComponents(scored, sourceSnippets(sources)); comps != nil {
				output["components"] = comps
			}
		}

		jsonBytes, _ := json.Marshal(output)
		deps.Metrics.RecordToolCall("search_and_scrape", time.Since(start), nil, "", false)
		auditToolCallQuery(ctx, deps, "search_and_scrape", time.Since(start), nil, "", input.Query, map[string]any{"urls_scraped": scraped, "urls_replaced": replaced, "routing": rt})

		if input.SessionID != "" {
			trackSources(ctx, deps, input.SessionID, sourceOutputsToSources(sources))
		}

		// Large multi-page bundles link instead of inlining (#181) to keep context
		// lean; small results inline unchanged. Routing _meta rides on either shape.
		summary := fmt.Sprintf("search_and_scrape results for %q — %d pages scraped, %s combined content", input.Query, scraped, humanBytes(len(combined)))
		// sourceCount/status (#508): surfaced on the inline summary itself so a
		// caller can judge whether the linked artifact is worth a follow-up read
		// without one. status mirrors the already-computed complete/partial/failed
		// value; sourceCount mirrors scraped (len(sources)).
		extra := map[string]any{"sourceCount": scraped, "status": status}
		return withRoutingMeta(largeResultOrInlineWithFields(ctx, deps, jsonBytes, summary, extra), rt), nil, nil
	})
}

// refillExtra is how many results past num_results search_and_scrape asks the
// search for. They replace pages that fail or have no readable text (#900).
const refillExtra = 3

type scrapeResult struct {
	url         string
	title       string
	publishedAt string
	content     string
	cType       string
	structured  *scraper.StructuredData
	partial     bool
	wordCount   int
	// sparsityWarning is the pipeline's own note on thin content. For a PDF
	// with no text layer it says so, and emptyPageError reuses it.
	sparsityWarning string
	err             error
}

// unreadable reports whether a scrape gave no usable text: it failed, or its
// content was empty after cleanup.
func (r scrapeResult) unreadable() bool { return r.err != nil || r.content == "" }

// emptyPageError is the failure recorded for a page that scraped without an
// error but had no text left. For a PDF it keeps the pipeline's diagnosis
// (for example a scanned PDF with no text layer).
func emptyPageError(r scrapeResult) error {
	msg := "the page had no readable text after cleanup"
	if r.cType == "pdf" && r.sparsityWarning != "" {
		msg = r.sparsityWarning
	}
	return &scraper.ScrapeError{Kind: scraper.ErrContent, URL: r.url, Message: msg}
}

// scrapeCandidates returns the search results to try, in rank order, with
// exact duplicate URLs dropped (first one kept) and at most limit entries.
func scrapeCandidates(results []search.SearchResult, limit int) []search.SearchResult {
	out := make([]search.SearchResult, 0, min(len(results), limit))
	seen := make(map[string]bool, len(results))
	for _, r := range results {
		if len(out) == limit {
			break
		}
		if seen[r.URL] {
			continue
		}
		seen[r.URL] = true
		out = append(out, r)
	}
	return out
}

// searchOnListedHost reports a search answered by a provider the operator runs
// on a host in ALLOW_PRIVATE_HOSTS, such as a self-hosted SearXNG or degoog.
// With SEARCH_ROUTING on, p is the router and served names the provider that
// answered: a fallback to a public one does not count.
func searchOnListedHost(p search.Provider, served string) bool {
	if router, ok := p.(interface {
		ProviderByName(string) (search.Provider, bool)
	}); ok {
		if p, ok = router.ProviderByName(served); !ok {
			return false
		}
	}
	hosted, ok := p.(interface{ Endpoint() string })
	return ok && scraper.ListedURL(hosted.Endpoint())
}

// scrapeWithRefill scrapes the first n candidates in parallel. If some are
// unreadable, it runs one refill wave, also in parallel, over every unused
// candidate (see refillWave), and keeps the first readable ones in rank order
// until the shortfall is covered. The wave tries the whole pool, not one page
// per failure, because a refill page can fail too (a site that blocks scrapers
// often ranks twice). Results after the last page kept are dropped, with their
// failures, and pages still running at that point are cancelled. replaced
// counts readable refills kept. Total attempts never exceed len(candidates).
// The refill is skipped once ctx is done, since nobody is waiting for it.
func scrapeWithRefill(ctx context.Context, deps Dependencies, candidates []search.SearchResult, n, maxLen int) (results []scrapeResult, replaced int) {
	first := candidates[:min(n, len(candidates))]
	results = parallelScrape(ctx, deps, first, maxLen)
	failed := 0
	for _, r := range results {
		if r.unreadable() {
			failed++
		}
	}
	pool := candidates[len(first):]
	if failed == 0 || len(pool) == 0 || ctx.Err() != nil {
		return results, 0
	}
	kept, replaced := refillWave(ctx, deps, pool, failed, maxLen)
	return append(results, kept...), replaced
}

type sourceOutput struct {
	URL         string                `json:"url"`
	Title       string                `json:"title,omitempty"`
	Content     string                `json:"content"`
	ContentType string                `json:"contentType"`
	Trust       string                `json:"trust"`
	Scores      *content.QualityScore `json:"scores,omitempty"`
	// Typed source classification (#62) — additive, always present.
	SourceType     string `json:"sourceType,omitempty"`
	AuthorityTier  string `json:"authorityTier,omitempty"`
	DomainCategory string `json:"domainCategory,omitempty"`
	// Claim evidence (#66) — present only when the `claim` param was supplied and
	// the source contained relevant sentences. Evidence, not a verdict.
	ClaimSignal  string   `json:"claimSignal,omitempty"`
	KeySentences []string `json:"keySentences,omitempty"`
	// ExtractionQuality/WordCount (#358) mirror scrape_page's per-source signals:
	// ExtractionQuality reflects pipeline TIER EXHAUSTION ("partial"/"complete");
	// WordCount is the content-volume signal used to compute the summary's
	// sparseSources count. Both additive; omitempty keeps a non-thin,
	// non-partial source's shape unchanged.
	ExtractionQuality string `json:"extractionQuality,omitempty"`
	WordCount         int    `json:"wordCount,omitempty"`
	// PaywallSuspected mirrors scrape_page: a short page that is probably the
	// free preview of a paywalled article (content.PaywallSuspected).
	PaywallSuspected bool `json:"paywallSuspected,omitempty"`
	// PublishedAt (#356) mirrors the originating search.SearchResult's date
	// signal — set only by providers whose response carried one.
	PublishedAt string `json:"publishedAt,omitempty"`
}

// scoredSourcesFrom adapts the tool's sourceOutput slice to the content
// package's ScoredSource, reusing the already-computed quality scores so
// recommendations/components require no second scoring pass.
func scoredSourcesFrom(sources []sourceOutput) []content.ScoredSource {
	out := make([]content.ScoredSource, 0, len(sources))
	for _, s := range sources {
		var score content.QualityScore
		if s.Scores != nil {
			score = *s.Scores
		}
		out = append(out, content.ScoredSource{
			URL:     s.URL,
			Title:   s.Title,
			Score:   score,
			HasText: s.Content != "",
		})
	}
	return out
}

// sourceSnippets maps each source URL to a short leading excerpt for card
// components, drawn from the content already extracted.
func sourceSnippets(sources []sourceOutput) map[string]string {
	m := make(map[string]string, len(sources))
	for _, s := range sources {
		m[s.URL] = s.Content
	}
	return m
}

func parallelScrape(ctx context.Context, deps Dependencies, searchResults []search.SearchResult, maxLen int) []scrapeResult {
	var wg sync.WaitGroup
	results := make([]scrapeResult, len(searchResults))

	for i, sr := range searchResults {
		wg.Add(1)
		go func(idx int, sr search.SearchResult) {
			defer wg.Done()
			results[idx] = scrapeOne(ctx, deps, sr, maxLen)
			progressFrom(ctx).Step("read " + sr.URL)
		}(i, sr)
	}
	wg.Wait()
	return results
}

// scrapeOne scrapes one search result and processes its content.
func scrapeOne(ctx context.Context, deps Dependencies, sr search.SearchResult, maxLen int) scrapeResult {
	result, err := deps.Scraper.Scrape(ctx, sr.URL, maxLen)
	if err != nil {
		return scrapeResult{url: sr.URL, title: sr.Title, publishedAt: sr.PublishedAt, err: err}
	}
	processedContent, _ := deps.Content.Process(result.Content, maxLen)
	// Count the delivered content, not the pre-Process scrape (#822).
	wordCount := content.WordCount(processedContent)
	return scrapeResult{
		url:         sr.URL,
		title:       sr.Title,
		publishedAt: sr.PublishedAt,
		content:     processedContent,
		cType:       result.ContentType,
		structured:  result.StructuredData,
		partial:     result.Partial,
		wordCount:   wordCount,
		// Set by stampSparsity on every pipeline result.
		sparsityWarning: result.SparsityWarning,
	}
}

// refillWave scrapes every page in pool at once and returns the results to
// keep, in rank order: all of them up to and including the page that covers the
// last of need gaps. As soon as the readable pages at the front of the pool
// cover need, the pages still running are cancelled, so a slow page ranked
// after the cover cannot hold the call up or use a scrape slot. If the pool
// cannot cover need, every result comes back. replaced counts the readable
// pages kept.
func refillWave(ctx context.Context, deps Dependencies, pool []search.SearchResult, need, maxLen int) (kept []scrapeResult, replaced int) {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()

	res := make([]scrapeResult, len(pool))
	done := make([]bool, len(pool))
	finished := make(chan int, len(pool))
	for i, sr := range pool {
		go func(i int, sr search.SearchResult) {
			res[i] = scrapeOne(wctx, deps, sr, maxLen)
			finished <- i
		}(i, sr)
	}

	// cover returns how many leading results are final and hold need readable
	// pages, or 0 when the finished prefix does not cover need yet.
	cover := func() int {
		readable := 0
		for j := 0; j < len(pool) && done[j]; j++ {
			if !res[j].unreadable() {
				readable++
			}
			if readable == need {
				return j + 1
			}
		}
		return 0
	}
	keep := len(pool)
	for range pool {
		done[<-finished] = true
		if n := cover(); n > 0 {
			keep = n
			break
		}
	}
	// Reading res[:keep] is safe: each of those results was written before its
	// index went through the channel. Cancelled pages write only to higher
	// indices.
	cancel()
	for _, r := range res[:keep] {
		if !r.unreadable() {
			replaced++
		}
	}
	return res[:keep], replaced
}

func buildSourcesStructured(results []scrapeResult, query, claim string, filterByQuery bool) ([]sourceOutput, []string, int, int, []FailureInfo) {
	var sources []sourceOutput
	var combinedParts []string
	var failures []FailureInfo
	scraped := 0
	sparseSources := 0

	for _, r := range results {
		if r.unreadable() {
			// #900: an empty page is a failure too, so the caller sees it and
			// the refill can replace it.
			err := r.err
			if err == nil {
				err = emptyPageError(r)
			}
			failures = append(failures, failureFromScrapeError(r.url, err))
			continue
		}
		scraped++
		// Counted here, before the filterByQuery cut below: thin content
		// mechanically depresses scoreRelevance (little text to match query
		// keywords against), so filterByQuery disproportionately drops the very
		// sources sparseSources exists to flag. Counting pre-filter keeps
		// sparseSources aligned with `scraped` (also counted pre-filter) instead
		// of silently going to 0 whenever filterByQuery removes thin sources.
		if r.wordCount > 0 && r.wordCount < sparseWordThreshold {
			sparseSources++
		}

		score := content.ScoreQuality(content.QualityInput{
			Content: r.content,
			URL:     r.url,
			Title:   r.title,
			Query:   query,
		})

		if filterByQuery && score.Relevance < 0.3 {
			continue
		}

		// Typed classification (#62) — reuse the authority we just scored; no lens
		// on search_and_scrape.
		cls := content.ClassifySource(r.url, score.Authority, r.structured.Signals(), "", r.content)

		src := sourceOutput{
			URL:            r.url,
			Title:          r.title,
			Content:        r.content,
			ContentType:    r.cType,
			Trust:          untrustedContentTrust,
			Scores:         &score,
			SourceType:     cls.SourceType,
			AuthorityTier:  cls.AuthorityTier,
			DomainCategory: cls.DomainCategory,
			WordCount:      r.wordCount,
			PublishedAt:    r.publishedAt,
		}
		src.PaywallSuspected = content.PaywallSuspected(r.url, r.content, r.wordCount, r.structured.Signals())
		if r.partial {
			src.ExtractionQuality = "partial"
		} else {
			src.ExtractionQuality = "complete"
		}

		// Claim evidence (#66) — only when a claim was supplied and matched.
		if claim != "" {
			if ev := content.ExtractClaimEvidence(r.content, claim); len(ev.KeySentences) > 0 {
				src.ClaimSignal = ev.Signal
				src.KeySentences = ev.KeySentences
			}
		}

		sources = append(sources, src)
		combinedParts = append(combinedParts, r.content)
	}

	return sources, combinedParts, scraped, sparseSources, failures
}

// lowQualityDominanceWarning returns an advisory for issue #667:
// assembleCombined concatenates each source's content up to totalMaxLen
// purely by length, with no regard for the per-source quality score already
// computed by buildSourcesStructured. A single low-scoring, verbose source can
// therefore occupy most of the combined output while a higher-quality source
// in the same call is truncated more aggressively to fit the shared budget,
// with nothing surfacing that skew downstream. Pure function: sources and
// includedLens are index-aligned — includedLens[i] is how many bytes of
// source i actually made it into the combined output (post-dedup,
// post-truncation), from assembleCombined, not each part's raw pre-truncation
// length — a source truncated out of the budget must not be blamed for
// dominating output it was cut from. Fires only when some source scoring
// below threshold accounts for more than half of the actual combined content
// length; returns "" otherwise.
func lowQualityDominanceWarning(sources []sourceOutput, includedLens []int, threshold float64) string {
	total := 0
	for _, n := range includedLens {
		total += n
	}
	if total == 0 {
		return ""
	}
	for i, src := range sources {
		if i >= len(includedLens) || src.Scores == nil {
			continue
		}
		if src.Scores.Overall >= threshold {
			continue
		}
		share := float64(includedLens[i]) / float64(total)
		if share > 0.5 {
			return fmt.Sprintf(
				"%s scored low on quality (overall %.2f) but makes up %.0f%% of the combined content — weigh it with caution relative to the other sources.",
				src.URL, src.Scores.Overall, share*100,
			)
		}
	}
	return ""
}

// assembleCombined returns the truncated combined content plus, index-aligned
// with parts, how many bytes of each part actually made it into that output —
// the ground truth lowQualityDominanceWarning needs, since a part cut short or
// dropped entirely by the totalMaxLen budget contributed less (or nothing)
// versus its raw length.
func assembleCombined(parts []string, deduplicate bool, totalMaxLen int) (string, []int) {
	if deduplicate {
		for i, part := range parts {
			parts[i] = content.DedupContent(part)
		}
	}

	includedLens := make([]int, len(parts))
	var combined string
	for i, part := range parts {
		if len(combined)+len(part) > totalMaxLen {
			remaining := totalMaxLen - len(combined)
			if remaining > 0 {
				// Cut on a word or sentence boundary, never inside a character.
				// includedLens counts the bytes kept, not the budget left.
				kept := content.CutAt(part, remaining)
				combined += kept
				includedLens[i] = len(kept)
			}
			break
		}
		combined += part + "\n\n---\n\n"
		includedLens[i] = len(part)
	}
	return combined, includedLens
}
