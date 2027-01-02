package scraper

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-rod/stealth"
	"golang.org/x/net/idna"

	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
	"github.com/zoharbabin/web-researcher-mcp/internal/content"
)

type PipelineConfig struct {
	MaxConcurrency int
	// MaxBrowserConcurrency bounds concurrent browser-tier (go-rod) launches
	// separately from MaxConcurrency (#472). A browser scrape can hold its slot
	// for up to 30s (browser.go's per-page timeout) while every other tier
	// resolves in a few seconds at most; sharing one pool let a handful of slow
	// browser scrapes occupy every slot and starve fast markdown/stealth/html
	// requests for unrelated URLs. Zero ⇒ NewPipeline defaults it to 2.
	MaxBrowserConcurrency int
	// MaxConcurrencyPerTenant bounds how many of a SINGLE tenant's scrapes may
	// be in flight at once, across both tiers (#463) — a noisy-neighbor
	// fairness gate that sits IN FRONT OF the existing global semaphores, never
	// replacing them: a tenant hitting its own cap queues without touching any
	// other tenant's capacity, but total in-flight scrapes across all tenants
	// still can never exceed MaxConcurrency/MaxBrowserConcurrency either way.
	// Tenant identity comes only from auth.TenantIDFromContext(ctx) — never a
	// tool-call-supplied field, so a request cannot spoof another tenant's
	// fairness bucket. Zero or negative ⇒ NewPipeline defaults it to
	// MaxConcurrency (no per-tenant restriction beyond the existing global
	// cap — same behavior as before this field existed).
	MaxConcurrencyPerTenant int
	AllowPrivateIPs         bool
	// IsolateBrowserScrapes gives every browser scrape its own cookies and
	// cache. Set it when the server has more than one user.
	IsolateBrowserScrapes bool
	AllowedDomains        []string
	ChromePath            string
	ChromeNoSandbox       bool // every browser runs without Chrome's sandbox (CHROME_NO_SANDBOX)
	// BrowserStore downloads Chrome for machines with no browser; nil turns that off.
	BrowserStore *chrome.Store
	// BrowserIdleTimeout closes the browser pool's Chromium process after this
	// long with no scrapeBrowser/ExtractLinks call (#460), bounding how long a
	// single browser-tier scrape pins a Chromium process (and its Dock icon on
	// macOS) after activity stops. Zero disables the idle-close timer — the
	// browser stays open for the full server lifetime, same as before this
	// field existed. Unlike MaxConcurrency et al., this is NOT defaulted by
	// NewPipeline when zero: zero is a deliberate, documented "disabled" value
	// (see config.BrowserIdleTimeout), not an unset sentinel.
	BrowserIdleTimeout time.Duration
	// ExaAPIKey, when set, enables the Exa /contents extraction tier as a final
	// fallback (after markdown→stealth→html→browser all fail). Exa is a paid API,
	// so it is deliberately last: the free tiers win the overwhelming majority of
	// pages, and Exa only spends a request on the hard pages they cannot extract.
	// Empty (default) ⇒ the tier is absent and no Exa request is ever made.
	ExaAPIKey string
	// JinaAPIKey is optional (#270): the Jina Reader tier ("jina") is always
	// present in the pipeline, keyless free tier included — JinaAPIKey only
	// raises the free-tier rate limit via the Authorization header. Empty
	// (default) ⇒ requests are sent unauthenticated.
	JinaAPIKey string
	// JinaDisabled turns the Jina Reader tier off entirely (JINA_READER_DISABLED
	// env var), mirroring ChromePath=disabled for the browser tier. Unlike Exa
	// (opt-in via an API key), Jina runs unconditionally by default, so this is
	// the only way to remove its outbound dependency on r.jina.ai — e.g. for
	// hardened deployments or e2e tests that must stay network-free.
	JinaDisabled bool
	// TotalTimeout is the one overall deadline for a single Scrape, ScrapeRaw or
	// ScrapeWithProfile call (#853). It covers every tier, the document fallback
	// and the wait for a scrape slot, so per-tier timeouts can no longer add up
	// to minutes. Only this deadline becomes a typed ScrapeError; the caller's
	// own cancellation or deadline still passes through unchanged. Zero or
	// negative ⇒ NewPipeline defaults it to DefaultTotalTimeout.
	TotalTimeout time.Duration
	// MaxHTMLBytes bounds the decompressed HTML body each HTML-parsing tier reads
	// before extraction (stealth, html, patents). Zero ⇒ the NewPipeline default.
	MaxHTMLBytes int
	// MaxDocumentBytes bounds the document download (PDF/DOCX/PPTX) in scrapeDocument.
	// Zero ⇒ the NewPipeline default.
	MaxDocumentBytes int
	// HNFirebaseBase overrides the production HN Firebase base URL (for tests).
	// Empty (default) ⇒ https://hacker-news.firebaseio.com/v0
	HNFirebaseBase string
	// HNAlgoliaBase overrides the production HN Algolia base URL (for tests).
	// Empty (default) ⇒ https://hn.algolia.com/api/v1
	HNAlgoliaBase string
	// GitHubToken is the optional GITHUB_TOKEN (see internal/config), used only
	// to raise GitHub's unauthenticated rate limit for native README/blob/gist
	// content routing in scrape_page (#395). Never logged. Empty (default) ⇒
	// requests are sent unauthenticated.
	GitHubToken string
	// GitHubRawBase overrides the production raw.githubusercontent.com base URL
	// (for tests). Empty (default) ⇒ https://raw.githubusercontent.com
	GitHubRawBase string
	// GitHubAPIBase overrides the production api.github.com base URL (for
	// tests). Empty (default) ⇒ https://api.github.com
	GitHubAPIBase string
	// BskyAPIBase overrides the production Bluesky AT Protocol base URL (for
	// tests). Empty (default) ⇒ https://public.api.bsky.app/xrpc
	BskyAPIBase string
	// ShredditBase overrides the production Reddit shreddit base URL (for
	// tests). Empty (default) ⇒ https://www.reddit.com
	ShredditBase string
}

// ForumSignals holds engagement metadata extracted from forum pages (Reddit,
// HackerNews, Bluesky). Non-nil only when the page is identified as a forum
// post (#247).
type ForumSignals struct {
	// Platform is "reddit", "hackernews", or "bluesky".
	Platform string `json:"platform"`
	// Upvotes is the post score / upvote count. -1 means not found in page data.
	Upvotes int `json:"upvotes"`
	// Comments is the comment count. -1 means not found.
	Comments int `json:"comments"`
	// DatePublished is the ISO-8601 publication timestamp from structured data.
	DatePublished string `json:"datePublished,omitempty"`
	// AuthorName is the post author's display name (not a user ID).
	AuthorName string `json:"authorName,omitempty"`
	// CredibilityNote is a human-readable note for the AI when signals suggest
	// low engagement. Empty when engagement is normal.
	CredibilityNote string `json:"credibilityNote,omitempty"`
	// TopComments carries up to 5 top comments (by score descending) fetched
	// from Reddit's unauthenticated shreddit endpoint. Best-effort: nil when
	// unavailable (timeout, rate limit, parse error) — never blocks or errors
	// the parent scrape.
	TopComments []ForumComment `json:"topComments,omitempty"`
}

// ForumComment holds per-comment engagement data extracted from the Reddit
// shreddit endpoint. Body is plain text, truncated to 500 chars.
type ForumComment struct {
	Author    string `json:"author"`
	Score     int    `json:"score"`
	Body      string `json:"body"`
	Permalink string `json:"permalink,omitempty"`
	Created   string `json:"created,omitempty"`
}

type ScrapeResult struct {
	URL         string
	Content     string
	ContentType string
	Title       string
	Author      string
	SiteName    string
	PublishDate string
	Truncated   bool
	// HTTPStatus is 404 when the server answered 404 and the app still drew a
	// page, which the browser tier returned. 0 otherwise.
	HTTPStatus int
	// Partial is true when the fallback returned the best-effort result across
	// all tiers but none produced confidently-complete content. Informational;
	// never blocks or errors. False for direct-router results (youtube/twitter/document).
	Partial bool
	// Tier names the extraction tier that produced this result ("markdown",
	// "stealth", "html", "browser", "exa:cached"/"exa:crawled", "youtube",
	// "twitter", "document", "raw"). Provenance for the tool layer — surfaced so a
	// caller can see whether content came from a free tier or the paid Exa
	// fallback. Empty for results from tiers that predate this field.
	Tier string
	// WordCount is content.WordCount(Content) — a cheap, deterministic,
	// script-aware proxy for how much prose was actually extracted (plain
	// whitespace splitting alone undercounts CJK/Thai/Lao/Khmer/Myanmar text,
	// which has no inter-word spaces). Populated by Scrape for every
	// successful result (0 for ScrapeRaw, which returns an unprocessed body).
	WordCount int
	// SparsityWarning is non-empty when WordCount falls below
	// sparseWordThreshold, flagging that claim checks against this content may
	// be unreliable. This is a CONTENT-VOLUME signal, orthogonal to Partial
	// (which flags TIER EXHAUSTION): a non-Partial result from the confident
	// fast path can still be thin, and a Partial fallback can still clear the
	// threshold. Callers (verify_citation, audit_bibliography, search_and_scrape)
	// surface this alongside — never instead of — Partial.
	SparsityWarning string
	// scannedPages is the page count of a PDF that parsed but had no text layer
	// (scanned images). Not exported: stampSparsity turns it into SparsityWarning
	// and the document-route fallback uses it to keep the result (#828).
	scannedPages int
	// StructuredData holds machine-readable page metadata (JSON-LD, Open Graph,
	// citation_* tags) extracted by the HTML-extraction tiers (#46) — scrapeStealth
	// and scrapeHTML, the only tiers that parse a goquery.Document. The remaining
	// tiers (markdown, browser, raw, youtube, twitter, document) leave it nil.
	// Best-effort enrichment — a nil pointer means "absent" (no markup found, or
	// a non-HTML tier produced the result), never an error.
	StructuredData *StructuredData
	// ForumSignals holds engagement metadata (upvotes, comments, credibility) for
	// Reddit posts extracted from JSON-LD (#247). Nil for non-Reddit URLs.
	ForumSignals *ForumSignals
	// Highlights holds up to 5 top-scored transcript segments for YouTube videos
	// with a successfully extracted transcript of >= minHighlightSegments lines
	// (#284). Nil for non-YouTube URLs, the description-only fallback, and short
	// transcripts.
	Highlights []TranscriptHighlight
	// GitHubTrustSignals holds repo/owner/contributor/community-health/release
	// metadata for a github.com repo README scrape (#546). Nil for non-GitHub
	// URLs and GitHub blob/gist scrapes (no repo-level context); also nil when
	// every one of the five underlying API calls fails, but a failure of any
	// subset (including repo stats) still yields a non-nil value with only the
	// successful fields populated — the README is always returned regardless
	// (rule 3.2 graceful degradation).
	GitHubTrustSignals *GitHubTrustSignals
	// rawHTMLBytes is the size of the decompressed HTML the HTML-parsing tiers
	// (stealth, html) read before extraction. The pipeline reads it to detect a
	// JavaScript-rendered SPA shell — a large HTML payload that yielded little
	// extracted text — and to keep escalating to the JS-executing browser tier
	// instead of accepting the partial shell (see looksLikePartialShell). Zero
	// for tiers that don't parse raw HTML (markdown, browser, document, youtube,
	// twitter, raw). Unexported: pipeline-internal provenance, never serialized.
	rawHTMLBytes int
	// iframeCandidates holds up to maxIframeCandidates absolute http(s) URLs
	// lifted from server-rendered <iframe src> elements (#399) by the stealth
	// and html tiers, captured before their existing iframe-stripping step.
	// When the accumulated best-of result is a partial shell
	// (looksLikePartialShell) and carries candidates, tieredFallback
	// recursively re-scrapes up to maxIframeCandidates of them at one
	// recursion depth to recover real content hiding behind a cross-origin
	// wrapper (e.g. a HuggingFace Space). Unexported: pipeline-internal
	// provenance, never serialized.
	iframeCandidates []string
	// iframeFrom is the address of the document the candidates came from,
	// after redirects: the page that is answerable for them.
	iframeFrom string
	// rawBody is the tier's pre-extraction bytes: the decompressed HTML body
	// for stealth/html (before extractArticleContent/extractMainContent
	// strip it down to Content), the downloaded document bytes for
	// document/scrapeBodyAsPDF, the rendered DOM for browser (page.HTML()),
	// or simply a copy of Content for tiers with no separate extraction step
	// (markdown, jina, exa — their Content is already the tier's native,
	// unprocessed output). ScrapeRaw prefers this over Content so raw mode
	// returns unfiltered bytes while reusing the exact same tier-selection
	// logic (bot-wall/shell detection, escalation) as full mode, which
	// operates on Content throughout. Empty only for the native routes with
	// no HTTP body at all (YouTube, Twitter, Hacker News, Bluesky, GitHub
	// content) — ScrapeRaw falls back to Content for those. Unexported:
	// pipeline-internal, never serialized.
	rawBody string
	// rawTruncated reports whether rawBody was cut to maxLength. Every tier
	// that sets rawBody sets this too. ScrapeRaw copies it into Truncated.
	// Truncated itself describes Content only (#823). Unexported.
	rawTruncated bool
	// rawContentType is the real HTTP Content-Type header (or equivalent)
	// paired with rawBody, reported by ScrapeRaw instead of Content's coarse
	// constant ("html", "markdown", "pdf"). Unexported: pipeline-internal,
	// never serialized.
	rawContentType string
}

// StructuredData is page-embedded, machine-readable metadata lifted verbatim
// from the HTML (#46). It is UNTRUSTED external data, subject to the same trust
// boundary as scraped content. All fields are size-bounded at extraction time
// (see extractStructuredData in html.go) because content.Process never sees it.
type StructuredData struct {
	// JSONLD holds each valid <script type="application/ld+json"> block verbatim
	// (validated with json.Valid; invalid blocks skipped). RawMessage preserves
	// arbitrary schema.org shapes (object/array/@graph) losslessly.
	JSONLD []json.RawMessage `json:"jsonLd,omitempty"`
	// OpenGraph maps og:* and article:* meta[property] to content, keys kept
	// with their prefix (e.g. "og:title", "article:published_time").
	OpenGraph map[string]string `json:"openGraph,omitempty"`
	// Citation maps Highwire <meta name="citation_*"> to content, verbatim keys
	// (e.g. "citation_title", "citation_doi").
	Citation map[string]string `json:"citation,omitempty"`
}

// IsEmpty reports whether no structured data was captured. Nil-safe receiver so
// callers can use it on a possibly-nil pointer. Exported because the tools
// package reads it to decide whether to surface the field.
func (s *StructuredData) IsEmpty() bool {
	return s == nil || (len(s.JSONLD) == 0 && len(s.OpenGraph) == 0 && len(s.Citation) == 0)
}

// Signals reduces the rich StructuredData to the decoupled signals the content
// package needs for typed source classification (#62): the top-level Schema.org
// @type of each JSON-LD block, and whether Highwire citation_* meta was present.
// Returns a non-nil result with zero fields when empty/nil. Keeping the JSON-LD
// @type parse here (the scraper already owns the raw blocks) means the content
// package never imports scraper.
func (s *StructuredData) Signals() content.StructuredSignals {
	if s == nil {
		return content.StructuredSignals{}
	}
	sig := content.StructuredSignals{HasCitationMeta: len(s.Citation) > 0}
	var free, paywalled bool
	for _, raw := range s.JSONLD {
		if t := jsonLDTopType(raw); t != "" {
			sig.SchemaTypes = append(sig.SchemaTypes, t)
		}
		f, p := jsonLDAccess(raw)
		free, paywalled = free || f, paywalled || p
	}
	switch {
	case paywalled:
		v := false
		sig.AccessibleForFree = &v
	case free:
		v := true
		sig.AccessibleForFree = &v
	}
	return sig
}

// jsonLDAccess walks a JSON-LD block (object, array, @graph, hasPart) and
// reports whether any node declares schema.org isAccessibleForFree true (free)
// or false (paywalled). The value may be a JSON bool or a string such as
// "False" (schema.org Boolean). Neither is set when the markup is absent.
func jsonLDAccess(raw json.RawMessage) (free, paywalled bool) {
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return false, false
	}
	var walk func(any)
	walk = func(n any) {
		switch v := n.(type) {
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			switch a := v["isAccessibleForFree"].(type) {
			case bool:
				free, paywalled = free || a, paywalled || !a
			case string:
				switch strings.ToLower(strings.TrimSpace(a)) {
				case "true", "https://schema.org/true":
					free = true
				case "false", "https://schema.org/false":
					paywalled = true
				}
			}
			walk(v["@graph"])
			walk(v["hasPart"])
			walk(v["mainEntity"])
		}
	}
	walk(node)
	return free, paywalled
}

// jsonLDTopType extracts the top-level "@type" from a JSON-LD block. Schema.org
// allows @type to be a string or array of strings; both are handled. Returns the
// first/only type, or "".
func jsonLDTopType(raw json.RawMessage) string {
	var probe struct {
		Type json.RawMessage `json:"@type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || len(probe.Type) == 0 {
		return ""
	}
	var single string
	if err := json.Unmarshal(probe.Type, &single); err == nil {
		return single
	}
	var many []string
	if err := json.Unmarshal(probe.Type, &many); err == nil && len(many) > 0 {
		return many[0]
	}
	return ""
}

// stampTier records which extraction tier produced a result, unless the tier
// already set it (e.g. the Exa tier records "exa:cached" vs "exa:crawled"
// provenance and must not be overwritten). Nil-safe passthrough.
func stampTier(r *ScrapeResult, tier string) *ScrapeResult {
	if r != nil && r.Tier == "" {
		r.Tier = tier
	}
	return r
}

type Pipeline struct {
	client *http.Client
	// semaphore gates the fast HTTP-based tiers (markdown, stealth, jina, html,
	// exa) and every non-tiered route (YouTube, Twitter, HN, Bsky, GitHub
	// content, documents). browserSemaphore gates the browser tier separately
	// (#472) — kept as two independent pools rather than one shared pool sized
	// by tier so a burst of slow browser scrapes can never exhaust the slots
	// fast requests need, and vice versa.
	semaphore        chan struct{}
	browserSemaphore chan struct{}
	// tenantSemaphore and tenantBrowserSemaphore are per-tenant fair-share
	// sub-limiters (#463) acquired BEFORE semaphore/browserSemaphore
	// respectively: a tenant exhausting its own slots queues on its own
	// bucket without ever touching the global channel another tenant needs,
	// while the global channel still caps total in-flight scrapes across all
	// tenants combined. Each Pipeline instance owns its own pair — no
	// package-level state, so two Pipeline instances never share tenant
	// fairness data.
	tenantSemaphore        *tenantLimiter
	tenantBrowserSemaphore *tenantLimiter
	config                 PipelineConfig
}

func NewPipeline(cfg PipelineConfig) *Pipeline {
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = 5
	}
	if cfg.MaxBrowserConcurrency <= 0 {
		cfg.MaxBrowserConcurrency = 2
	}
	if cfg.MaxConcurrencyPerTenant <= 0 {
		cfg.MaxConcurrencyPerTenant = cfg.MaxConcurrency
	}
	if cfg.TotalTimeout <= 0 {
		cfg.TotalTimeout = DefaultTotalTimeout
	}
	if cfg.MaxHTMLBytes <= 0 {
		cfg.MaxHTMLBytes = 8 << 20 // 8 MB
	}
	if cfg.MaxDocumentBytes <= 0 {
		cfg.MaxDocumentBytes = 50 << 20 // 50 MB
	}

	// Each tier's per-tenant bucket is capped at that tier's own global pool
	// size: a per-tenant allowance larger than the tier's total capacity is
	// meaningless (the global semaphore acquired right after already caps it),
	// so clamping here just keeps the bucket's own size an honest reflection of
	// its real ceiling.
	fastPerTenant := cfg.MaxConcurrencyPerTenant
	if fastPerTenant > cfg.MaxConcurrency {
		fastPerTenant = cfg.MaxConcurrency
	}
	browserPerTenant := cfg.MaxConcurrencyPerTenant
	if browserPerTenant > cfg.MaxBrowserConcurrency {
		browserPerTenant = cfg.MaxBrowserConcurrency
	}

	p := &Pipeline{
		client:                 NewSSRFSafeClient(cfg.AllowPrivateIPs),
		semaphore:              make(chan struct{}, cfg.MaxConcurrency),
		browserSemaphore:       make(chan struct{}, cfg.MaxBrowserConcurrency),
		tenantSemaphore:        newTenantLimiter(fastPerTenant, 0),
		tenantBrowserSemaphore: newTenantLimiter(browserPerTenant, 0),
		config:                 cfg,
	}
	p.holdRedirects(p.client)
	return p
}

// fastSlotHeld marks a context whose caller already holds a fast-tier slot.
type fastSlotHeld struct{}

// acquireTier blocks until a slot is free in the semaphore pool for the given
// tier name, or ctx is done, whichever happens first (#472). "browser" draws
// from the small, dedicated browserSemaphore; every other tier name —
// including "" for the non-tiered native routes (YouTube/Twitter/HN/Bsky/
// GitHub-content/document) — draws from the shared fast-tier semaphore. The
// returned release func must be called exactly once when the caller's single
// attempt (not the whole multi-tier fallback sequence) finishes, so a slow
// browser attempt never occupies a slot a fast markdown/html request needs.
//
// Before touching either global semaphore, it first acquires a per-tenant
// slot (#463) from tenantSemaphore/tenantBrowserSemaphore, keyed SOLELY by
// auth.TenantIDFromContext(ctx) — never any tool-call-supplied field, so a
// request cannot spoof another tenant's fairness bucket. A tenant that has
// exhausted its own per-tenant allowance blocks on its own bucket, which
// never blocks or is blocked by any other tenant's bucket; the global
// semaphore acquired second still bounds total in-flight scrapes across every
// tenant combined, exactly as before this change.
func (p *Pipeline) acquireTier(ctx context.Context, tier string) (func(), error) {
	if tier != "browser" && ctx.Value(fastSlotHeld{}) != nil {
		return func() {}, nil
	}
	sem := p.semaphore
	tenantSem := p.tenantSemaphore
	if tier == "browser" {
		sem = p.browserSemaphore
		tenantSem = p.tenantBrowserSemaphore
	}

	tenantID := tenantBucketKey(ctx)
	releaseTenant, err := tenantSem.acquire(ctx, tenantID)
	if err != nil {
		return nil, err
	}

	select {
	case sem <- struct{}{}:
		return func() {
			<-sem
			releaseTenant()
		}, nil
	case <-ctx.Done():
		releaseTenant()
		return nil, ctx.Err()
	}
}

// tenantBucketKey resolves the fairness-bucket key for ctx: the authenticated
// tenant ID from auth.TenantIDFromContext, normalized so an explicit empty
// string (as opposed to no value at all — TenantIDFromContext already
// defaults that case to "default") still lands in the shared default bucket
// rather than getting its own unbounded lane. This is the ONLY source of
// tenant identity the limiter ever consults — no tool input field is read
// here, so a request cannot claim another tenant's bucket or a private one of
// its own by passing a tenant-like parameter.
func tenantBucketKey(ctx context.Context) string {
	if id := auth.TenantIDFromContext(ctx); id != "" {
		return id
	}
	return defaultTenantBucket
}

func (p *Pipeline) scrape(ctx context.Context, rawURL string, maxLength int) (*ScrapeResult, error) {
	// Single validation chokepoint for every entry path (scrape_page and
	// search_and_scrape both flow through here). Rejects non-http(s) schemes
	// and empty hosts before any network or semaphore work.
	if err := validateScrapeURL(rawURL); err != nil {
		return nil, validationError(rawURL, "", err, err.Error())
	}

	url := rawURL

	if !p.isDomainAllowed(url) {
		return nil, validationError(url, "", nil, "access blocked: domain not in allowed list")
	}

	// The tiered fallback path (default case) acquires per-tier-attempt
	// internally (#472), not here, so a slow browser attempt can't hold a slot
	// this call's fast tiers need for an unrelated concurrent request. Every
	// native route below has no internal tier ladder, so it acquires one
	// fast-tier slot up front for its single attempt, same as pre-#472.
	var nativeRoute func() (*ScrapeResult, error)
	isDocRoute := isDocumentURL(url)
	switch {
	case isYouTubeURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeYouTube(ctx, url, maxLength) }
	case isTwitterURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeTwitter(ctx, url, maxLength) }
	case isHNURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeHN(ctx, url, maxLength) }
	case isBskyURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeBsky(ctx, url, maxLength) }
	case isGitHubContentURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeGitHubContent(ctx, url, maxLength) }
	case isDocRoute:
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeDocument(ctx, url, maxLength) }
	}

	// A scrape carrying vault cookies (issue #241) must read the login-gated page
	// itself: the API-backed native routes would return the public view instead,
	// so only document downloads keep their route (they send the cookies too).
	if len(cookiesFrom(ctx)) > 0 && !isDocRoute {
		nativeRoute = nil
	}

	var result *ScrapeResult
	var err error
	if nativeRoute != nil {
		release, aerr := p.acquireTier(ctx, "")
		if aerr != nil {
			return nil, aerr
		}
		// The route's slot also covers any tiers it falls back to, which run one
		// at a time. Taking a second one deadlocks when the pool is full.
		outer := ctx
		ctx = context.WithValue(ctx, fastSlotHeld{}, true)
		result, err = nativeRoute()
		ctx = outer
		release()
		// A document-suffixed URL (.pdf/.docx/.pptx) is not always what it
		// claims: some publishers 30x a legacy document link through a
		// cookie/IDP consent handshake and land on the ordinary HTML article
		// page instead of a real document (#631 — nature.com's OA "grover"
		// redirect for 10.1038/nature12373.pdf ends on the HTML page, not a
		// PDF). scrapeDocument has no anti-bot header spoofing and no tier
		// ladder of its own, so on any failure (redirect-cap abort, non-2xx,
		// or a document-parse error because the fetched bytes turned out to
		// be HTML) retry through the same tiered HTML pipeline ordinary pages
		// use, instead of giving up outright.
		// It also runs when the route returns empty content or a bot-wall stub
		// with a nil error (an Imperva page at a .pdf URL, #828).
		if isDocRoute && needsDocFallback(result, err) {
			result, err = p.scrapeWithTieredFallback(ctx, url, maxLength)
			result, err = docFallbackResult(url, result, err)
		}
	} else {
		result, err = p.scrapeWithTieredFallback(ctx, url, maxLength)
	}

	if err != nil {
		// A ctx cancellation/deadline surfaces from acquireTier as the bare
		// context error, not a *ScrapeError — pass it through as-is rather
		// than reclassifying it via string-matching (#472; matches the
		// pre-existing contract callers already depend on, e.g.
		// TestPipeline_ScrapeContextCanceled).
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, classifyRawError(err, url)
	}
	stampSparsity(result)
	return result, nil
}

// sparseWordThreshold is the WordCount below which SparsityWarning fires.
// Shared with the tool layer via content.SparseWordThreshold.
const sparseWordThreshold = content.SparseWordThreshold

// stampSparsity populates WordCount and SparsityWarning from r.Content.
// Deliberately called once, at the single point every scrape path (direct
// router or tiered fallback) converges back into Scrape, so every caller
// gets the signal regardless of which tier produced the result.
//
// WordCount uses content.WordCount, not strings.Fields, so CJK/Thai/Lao/Khmer
// articles (which have no inter-word spaces) don't collapse to a handful of
// "words" and trip a false SparsityWarning on genuinely complete content.
func stampSparsity(r *ScrapeResult) {
	if r == nil {
		return
	}
	r.WordCount, r.SparsityWarning = content.SparsityWarning(r.Content)
	if r.WordCount == 0 && r.scannedPages > 0 {
		r.SparsityWarning = fmt.Sprintf("PDF has %d pages but no text layer (scanned images). OCR is not supported.", r.scannedPages)
	}
}

// needsDocFallback reports whether a document-route result should be retried
// through the tiered pipeline: it failed, came back empty, or is a bot-wall stub
// (e.g. an Imperva HTML page served at a .pdf URL, #828). A PDF that parsed with
// pages but no text layer is a real answer, so it is kept.
func needsDocFallback(r *ScrapeResult, err error) bool {
	if err != nil || r == nil {
		return true
	}
	if r.scannedPages > 0 {
		return false
	}
	return strings.TrimSpace(r.Content) == "" || r.walled()
}

// walled reports whether r is a bot wall or a challenge page instead of the
// page asked for.
func (r *ScrapeResult) walled() bool {
	return content.LooksLikeBotWall(r.Content) || content.IsChallengePage(r.Title, r.Content)
}

// docFallbackResult turns a still-empty result of the document-route fallback
// into an error. Every tier came back empty or walled, so an empty success
// would be misleading (#828). A scanned PDF is not an error.
func docFallbackResult(url string, r *ScrapeResult, err error) (*ScrapeResult, error) {
	if err != nil || r == nil || r.scannedPages > 0 {
		return r, err
	}
	if r.walled() {
		return nil, blockedError(url, r.Tier, nil, "document URL returned a bot-wall page and every tier failed")
	}
	if strings.TrimSpace(r.Content) == "" {
		return nil, contentError(url, "document URL returned no extractable content from any tier")
	}
	return r, nil
}

// scrapeWithTieredFallback runs the free-tier ladder (markdown -> stealth ->
// html -> browser -> optional paid Exa), following up to maxIframeCandidates
// cross-origin <iframe src> URLs one level deep the moment ANY tier's own
// result looks like a partial shell (#399). Thin wrapper preserving the
// original 3-arg signature for its existing call sites; depth-aware
// recursion lives in tieredFallback.
func (p *Pipeline) scrapeWithTieredFallback(ctx context.Context, url string, maxLength int) (*ScrapeResult, error) {
	return p.tieredFallback(ctx, url, maxLength, 0, false)
}

// tieredFallback runs the same tier ladder and escalation logic (bot-wall/
// shell detection, iframe-follow) for both full and raw mode — raw's whole
// point is to reuse this exact anti-bot escalation rather than a separate,
// weaker single-shot fetch. raw=true only changes which tiers participate:
// jina and exa are cloud proxies that never see the target's own bytes (their
// "content" is already a third party's processed output, not the page's
// verbatim response), so they are excluded — every remaining tier
// (markdown/stealth/html/browser) populates rawBody/rawContentType alongside
// its normal extracted Content, which ScrapeRaw prefers once a winner is
// picked. The escalation decisions themselves (bot-wall, shell, best-of)
// still key off Content, exactly as in full mode: a tier that got past an
// anti-bot wall produces real extracted text, so Content remains a faithful
// proxy for "did this tier's raw fetch actually succeed."
func (p *Pipeline) tieredFallback(ctx context.Context, url string, maxLength, depth int, raw bool) (*ScrapeResult, error) {
	type namedTier struct {
		name string
		fn   func(context.Context, string, int, bool) (*ScrapeResult, error)
	}

	hasBrowser := p.browserEnabled()

	// For known SPA domains, prefer the browser scraper first
	if hasBrowser && isSPADomain(url) {
		release, aerr := p.acquireTier(ctx, "browser")
		if aerr != nil {
			return nil, aerr
		}
		result, err := p.scrapeBrowser(ctx, url, maxLength, raw)
		release()
		if err == nil && result != nil && len(result.Content) > 100 && !result.walled() {
			return stampTier(result, "browser"), nil
		}
	}

	tiers := []namedTier{
		{"markdown", p.scrapeMarkdown},
		{"stealth", p.scrapeStealth},
	}

	// jina and exa are cloud proxies: they fetch the target URL themselves and
	// hand back their own processed extraction, never the target's verbatim
	// response bytes. Raw mode's contract is "unfiltered bytes from the
	// regular pipeline" — a third party's rendering doesn't satisfy that, so
	// both are excluded when raw=true rather than mislabeling their output as
	// the page's own raw body.
	//
	// A scrape carrying vault cookies (issue #241) also skips both: neither can
	// see a login-gated page, and the URL of an authenticated page should not be
	// sent to a third party. An allowlist skips them too: they follow redirects
	// on their own side, where it cannot be applied.
	hasCookies := len(cookiesFrom(ctx)) > 0
	if !raw && !hasCookies && !p.restricted() {
		tiers = append(tiers, namedTier{"jina", p.scrapeJina})
	}
	tiers = append(tiers, namedTier{"html", p.scrapeHTML})

	if hasBrowser {
		tiers = append(tiers, namedTier{"browser", p.scrapeBrowser})
	}

	// Exa /contents is the LAST tier: a paid neural extractor that recovers the
	// hard pages the free tiers cannot. It runs only when configured and only
	// after every free tier has failed to extract >100 bytes — so the common
	// path never incurs Exa cost. Skipped on a recursive iframe-follow call
	// (depth > 0, #399): the paid tier is reserved for the top-level URL the
	// caller actually asked for, not spent on a candidate the pipeline chose
	// to follow speculatively. Also skipped entirely in raw mode (see jina
	// above — same cloud-proxy incompatibility, plus it is a paid tier raw
	// mode must never trigger).
	if p.config.ExaAPIKey != "" && depth == 0 && !raw && !hasCookies && !p.restricted() {
		tiers = append(tiers, namedTier{"exa", p.scrapeExa})
	}

	type tierOutcome struct {
		name   string
		result *ScrapeResult
		err    error
	}

	var outcomes []tierOutcome
	// best is the longest non-bot-wall result seen so far across all tiers. It is
	// the deterministic fallback when no tier produces confidently-complete
	// content (e.g. a partial SPA shell is the only thing the HTTP tiers can get
	// and the browser tier is unavailable): we return the most content extracted,
	// never silently drop to an error.
	var best *ScrapeResult
	// iframeSeen dedupes candidate URLs across tiers within this one call: the
	// stealth and html tiers typically parse the same markup and extract the
	// same <iframe src> values, so without this a shell flagged by both would
	// re-fetch (and re-run the full recursive tier ladder against) the same
	// candidate twice. Populated lazily; nil until the first shell is seen.
	var iframeSeen map[string]bool

	for _, tier := range tiers {
		release, aerr := p.acquireTier(ctx, tier.name)
		if aerr != nil {
			// Keep what the earlier tiers saw, so an overall-deadline error can
			// name the tiers tried (#853). The wrappers unwrap it again.
			var tried []string
			for _, o := range outcomes {
				tried = append(tried, tierSummary(o.name, o.result, o.err))
			}
			return nil, &tierAbortError{cause: aerr, tried: strings.Join(tried, ", ")}
		}
		result, err := tier.fn(ctx, url, maxLength, raw)
		release()
		// A bot/JS-wall interstitial (e.g. "Checking your browser…", a CAPTCHA shell)
		// is returned with a 200 and short placeholder text. Do NOT accept it as
		// content — record it as a blocked outcome so the composite error is
		// ErrBlocked, not a misleading low-quality success.
		if err == nil && result != nil && result.walled() {
			outcomes = append(outcomes, tierOutcome{tier.name, nil, blockedError(url, tier.name, nil, "bot/JS-wall interstitial")})
			continue
		}
		// In raw mode, Content's length is not the right success signal: a
		// non-prose body (JSON, plain text) legitimately extracts almost no
		// Content on a fully successful fetch, since extraction looks for prose
		// elements such a response simply has none of. rawBody is what raw mode
		// actually returns, so any non-empty rawBody from a tier that wasn't
		// bot-walled and doesn't look like a JS-rendered SPA shell (still
		// detected via looksLikePartialShell's Content/rawHTMLBytes signals,
		// which stay meaningful regardless of mode) is accepted immediately —
		// raw mode has no "confidently complete text" quality bar to clear, so
		// there is nothing to gain by escalating further once real bytes exist.
		if err == nil && result != nil && raw && result.rawBody != "" && !looksLikePartialShell(result) {
			return stampTier(result, tier.name), nil
		}
		// A shell's own extracted text is often well under 100 bytes (e.g. a
		// one-line "Refreshing" blurb) — the byte-count floor below exists to
		// weed out truly-empty tier failures, not shells, so it is relaxed
		// whenever the tier found iframe candidates worth following. Without
		// this, a thin-but-iframe-bearing result would fall straight to the
		// generic best-of branch and never reach looksLikePartialShell/
		// followIframeCandidates at all (the exact gap stealth.go's own
		// early-return fix already addresses one layer down, at extraction
		// time — this is the matching fix at the tier-loop layer).
		if err == nil && result != nil && (len(result.Content) > 100 || len(result.iframeCandidates) > 0) {
			stamped := stampTier(result, tier.name)
			if looksLikePartialShell(stamped) {
				// This tier's own result looks like a shell (SPA stub, or — as with
				// Exa, #399 live-testing finding — a thin neural-extraction result
				// that happens to clear looksLikePartialShell's word-count bar for
				// non-HTML-parsing tiers). Try iframe-follow right here, at the
				// point of detection, rather than deferring to a single post-loop
				// check: deferring meant that whichever tier happened to run last
				// decided whether iframe-follow ever got a turn at all, regardless
				// of what an earlier tier had already found. See #399 comment
				// thread for the live case this fixes.
				if depth == 0 && len(stamped.iframeCandidates) > 0 {
					if iframeSeen == nil {
						iframeSeen = make(map[string]bool)
					}
					if inner := p.followIframeCandidates(ctx, stamped, maxLength, depth, iframeSeen, raw); inner != nil {
						merged := betterResult(stamped, inner)
						if merged == inner && !looksLikePartialShell(inner) {
							// Recovered content beat the shell on quality AND is itself
							// confidently complete — return immediately, skipping any
							// remaining tiers (including browser and the paid Exa tier).
							return inner, nil
						}
						// Either the shell text still scores higher (e.g. a
						// decorative/near-empty iframe), or the recovered content is
						// itself thin — keep escalating to remaining tiers, but carry
						// forward whichever of the two is better quality.
						stamped = merged
					}
				}
				best = betterResult(best, stamped)
				outcomes = append(outcomes, tierOutcome{tier.name, stamped, nil})
				continue
			}
			// The >100-byte floor above is relaxed only to let a thin-but-
			// iframe-bearing result reach the shell check. A result that
			// clears that relaxed gate, is NOT a shell, but is still <=100
			// bytes (e.g. a short genuinely-complete page carrying an
			// unrelated ad/chat iframe) is not confidently complete on its
			// own — record it as a fallback candidate and keep escalating,
			// exactly as any other short result would (see #400 review).
			if len(stamped.Content) <= 100 {
				best = betterResult(best, stamped)
				outcomes = append(outcomes, tierOutcome{tier.name, stamped, nil})
				continue
			}
			// Confident, complete content wins immediately — same latency as before
			// for the overwhelming majority of pages.
			return stamped, nil
		}
		outcomes = append(outcomes, tierOutcome{tier.name, result, err})
		if result != nil && len(result.Content) > 0 && !result.walled() {
			best = betterResult(best, stampTier(result, tier.name))
		}
	}

	// No tier produced confidently-complete content. Return whichever tier
	// extracted the MOST — the deterministic best-of fallback (e.g. the stealth
	// shell when the browser tier was unavailable or also thin).
	if best != nil && len(best.Content) > 0 {
		best.Partial = true
		return best, nil
	}

	// Compose a diagnostic error showing what each tier saw. When tiers disagree
	// on the kind, the MOST DEFINITIVE diagnosis wins (scrapeKindPriority) — never
	// the last one seen. This is what stops a later tier's transient failure (e.g.
	// the browser tier's launch/eval error on an empty page) from masking an
	// earlier tier's authoritative signal: a 404 the HTTP tiers already saw must
	// surface as not_found, not as the browser tier's content_empty/browser error.
	var parts []string
	allNetwork := true
	var downloading error
	highestKind := ErrContent
	bestPriority := -1
	for _, o := range outcomes {
		switch {
		case o.err != nil:
			if errors.Is(o.err, chrome.ErrDownloading) {
				downloading = chrome.ErrDownloading
			}
			parts = append(parts, fmt.Sprintf("%s: %s", o.name, sanitizeTierError(o.err)))
			if se, ok := o.err.(*ScrapeError); ok {
				// A pure-network failure leaves allNetwork true so a run where
				// every tier merely timed out is still reported as retryable
				// network; anything else is a definite per-tier diagnosis.
				if se.Kind != ErrNetwork {
					allNetwork = false
				}
				if pr := scrapeKindPriority(se.Kind); pr > bestPriority {
					bestPriority = pr
					highestKind = se.Kind
				}
			} else {
				allNetwork = false
			}
		case o.result != nil:
			parts = append(parts, fmt.Sprintf("%s: %d bytes", o.name, len(o.result.Content)))
			allNetwork = false
		default:
			parts = append(parts, fmt.Sprintf("%s: empty", o.name))
			allNetwork = false
		}
	}
	if allNetwork && len(outcomes) > 0 {
		highestKind = ErrNetwork
	}

	detail := strings.Join(parts, ", ")
	msg := fmt.Sprintf("no content extracted from %s (%s)", url, detail)

	// An SSRF / private-IP / blocked-hostname denial is a permanent security
	// rejection even when the per-tier errors were wrapped as generic network
	// errors (each tier's SSRF-safe client reports it inside its message). Such a
	// denial must never be presented as a retryable network failure, so detect it
	// in the composite detail and classify the whole result as validation.
	if isSSRFDenial(detail) || strings.Contains(detail, errDomainNotAllowed.Error()) {
		highestKind = ErrValidation
	}

	// The browser has not had its turn yet, so "blocked" or "empty" from the
	// simpler tiers is not the last word on this page.
	if downloading != nil && scrapeKindPriority(highestKind) <= scrapeKindPriority(ErrBlocked) {
		highestKind = ErrBrowser
	}

	return nil, &ScrapeError{Kind: highestKind, Message: msg, Cause: downloading, URL: url}
}

// followIframeCandidates tries up to maxIframeCandidates server-rendered
// cross-origin <iframe src> URLs carried on shell — the wrapper-page pattern
// behind e.g. HuggingFace Spaces, where the real content lives at a different
// origin (#399). Called from tieredFallback the moment ANY tier's own result
// is flagged a shell, not after the whole tier loop completes — so no later
// tier (including a paid Exa result that clears looksLikePartialShell's
// word-count bar without actually being useful content) can prevent this from
// running just by returning first.
//
// seen dedupes candidate URLs across multiple tiers' calls within one
// tieredFallback invocation (stealth and html routinely parse the same
// markup and extract the same iframe src values); it is mutated in place and
// must be reused across calls at the same depth, never reset per-tier.
//
// Each candidate passes the same validateScrapeURL + isDomainAllowed gates
// every other scrape entry point uses, and the actual fetch goes through the
// same SSRF-safe client — a private/blocked-IP target is refused at connect
// time like any other URL. Evaluates every candidate up to the cap (not just
// the first success) and returns whichever recursed result scores highest via
// betterResult/contentQuality — so a decorative candidate (ad slot, payment
// frame) loses to a real-content candidate on its own merits, with no
// denylist needed. Returns nil if no candidate produced usable content.
func (p *Pipeline) followIframeCandidates(ctx context.Context, shell *ScrapeResult, maxLength, depth int, seen map[string]bool, raw bool) *ScrapeResult {
	tried := 0
	var best *ScrapeResult
	for _, candidate := range shell.iframeCandidates {
		if tried >= maxIframeCandidates {
			break
		}
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if err := validateScrapeURL(candidate); err != nil {
			continue
		}
		if !p.isDomainAllowed(candidate) {
			continue
		}
		tried++
		// A public page may not frame a listed internal site into the result.
		// The page is the document that named the frame, which after a
		// redirect is not the address that was asked for.
		if from, err := url.Parse(cmp.Or(shell.iframeFrom, shell.URL)); err == nil {
			if to, err := url.Parse(candidate); err == nil && leadsInward(from, to, p.config.AllowPrivateIPs) {
				continue
			}
		}
		inner, ierr := p.tieredFallback(ctx, candidate, maxLength, depth+1, raw)
		if ierr != nil || inner == nil || inner.walled() {
			continue
		}
		best = betterResult(best, inner)
	}
	return best
}

// shell-detection thresholds. Deliberately fixed constants, not tunables: the
// goal the user asked for is a WIDER but PREDICTABLE escalation rule, so the
// behavior is fully determined by the bytes a tier already read — no sampling,
// no scoring, no environment knobs.
const (
	// shellMaxTextBytes bounds the "little extracted text" half of the signal. A
	// result longer than this is substantial enough that re-rendering in a browser
	// is not worth the latency, even if its HTML:text ratio is high (a long article
	// on a heavy page). 2KB is ~1-2 short paragraphs — below a real article, above
	// the one-line above-the-fold blurb a server-rendered SPA shell ships.
	shellMaxTextBytes = 2048
	// shellMinHTMLRatio is the HTML-bytes-to-text-bytes ratio above which a short
	// result looks like a shell rather than a genuinely short page. An SPA ships a
	// large HTML payload (JS bundles, hydration JSON, empty mount divs) for a sliver
	// of text; a real short page ships little HTML AND little text. 20:1 cleanly
	// separates the two (sentra.app/research was ~50:1; a short static page is <5:1).
	shellMinHTMLRatio = 20
	// shellMaxWords is the word-count ceiling for the no-raw-HTML shell check
	// (rawHTMLBytes==0), where the ratio check has no denominator to work
	// with. It catches markdown-tier stubs — e.g. a markdown extractor that
	// returns nothing but a nav/cookie-banner sliver from a JS-rendered page.
	// It is NOT consulted when rawHTMLBytes > 0: a short result with a low
	// HTML:text ratio is a genuinely short but complete page, not a shell.
	shellMaxWords = 30
)

// looksLikePartialShell reports whether a tier result is most likely a
// JavaScript-rendered SPA shell — a large static HTML payload that extracted
// into only a sliver of readable text — rather than a genuinely short but
// complete page. It is the deterministic gate that lets the pipeline keep
// escalating to the JS-executing browser tier instead of accepting the shell.
//
// rawHTMLBytes is zero for tiers that don't parse raw HTML (markdown, browser,
// document, …), so the ratio check below can never see them. For those tiers
// only, word count is the sole available signal: a markdown-tier stub with
// fewer than shellMaxWords words (e.g. a nav/cookie-banner sliver from a
// JS-rendered page) is escalation-worthy even though rawHTMLBytes is zero.
// The browser tier is exempted from this word-count check: it already
// executed JS, so a short browser-tier result is a genuinely short page, not
// a shell to escalate past — there is nothing further to render.
//
// The word count itself uses content.WordCount, not strings.Fields: CJK,
// Thai, Lao, Khmer, and Myanmar text has no inter-word spaces, so a complete
// article in one of those scripts would otherwise collapse to a handful of
// whitespace-delimited "words" and be misclassified as a shell.
//
// For tiers that DID parse raw HTML (rawHTMLBytes > 0), the ratio check is the
// sole arbiter — the test is purely structural and uses only bytes the tier
// already read:
//   - the extracted text is short (<= shellMaxTextBytes), AND
//   - the raw HTML is at least shellMinHTMLRatio times larger than the text.
//
// Word count is deliberately NOT consulted when rawHTMLBytes > 0: a short
// result with a LOW HTML:text ratio (little HTML, little text) is a
// genuinely short but complete page — a tweet, a dictionary entry, a short
// Q&A answer — not a shell, regardless of how few words it contains. Flagging
// on word count alone would misclassify that content as Partial even though
// it was already fully and correctly extracted.
func looksLikePartialShell(r *ScrapeResult) bool {
	if r == nil {
		return false
	}
	// r.Content != "" excludes the truly-empty edge case: the tiered-fallback
	// loop never calls this on content that short anyway (it requires > 100
	// bytes before checking), so there is nothing here to escalate past.
	if r.rawHTMLBytes == 0 {
		if r.Tier == "browser" {
			return false
		}
		return r.Content != "" && content.WordCount(r.Content) < shellMaxWords
	}
	textLen := len(r.Content)
	if textLen == 0 || textLen > shellMaxTextBytes {
		return false
	}
	return r.rawHTMLBytes/textLen >= shellMinHTMLRatio
}

// contentQuality scores a result by effective prose bytes: raw length weighted
// by prose density (fraction of letters + spaces). Penalises nav/link shells
// dense in punctuation, digits, and slashes. Used only to order fallback
// candidates; never rejects a result. The incumbent wins on a tie so an
// equal-quality earlier (cheaper) tier is not displaced.
func contentQuality(r *ScrapeResult) float64 {
	if r == nil || len(r.Content) == 0 {
		return 0
	}
	letters, spaces := 0, 0
	for _, c := range r.Content {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			letters++
		case c == ' ' || c == '\t':
			spaces++
		}
	}
	density := float64(letters+spaces) / float64(len(r.Content))
	return float64(len(r.Content)) * density
}

// betterResult returns whichever of two results has higher effective prose
// quality, preferring the incumbent on a tie. Either argument may be nil.
func betterResult(incumbent, candidate *ScrapeResult) *ScrapeResult {
	if candidate == nil {
		return incumbent
	}
	if incumbent == nil || contentQuality(candidate) > contentQuality(incumbent) {
		return candidate
	}
	return incumbent
}

// scrapeRaw is the body of ScrapeRaw. It returns the page's unfiltered bytes by reusing the exact same
// tiered pipeline as Scrape (markdown -> stealth -> html -> browser, with the
// SPA-domain-first and iframe-follow escalation logic, all under the same
// anti-bot header spoofing) and SKIPPING ONLY the final extraction/
// content.Process sanitization step. This is deliberate: a bare single-shot
// fetch with weak headers gets CAPTCHA-walled on sites the tiered pipeline's
// stealth tier bypasses, so raw mode must get the same bot-wall detection and
// tier escalation as full mode — it must not run a separate, weaker path.
//
// It still enforces the same security guards as Scrape: validateScrapeURL,
// the SSRF-safe HTTP client, the domain allowlist, and a maxLength bound on
// the returned body. The returned ContentType is the server's real MIME type
// where available ("" for the handful of native routes with no HTTP body —
// YouTube, Twitter, Hacker News, Bluesky, GitHub content — which fall back to
// their normal extracted Content since they have no separate raw body to
// return). Callers MUST treat the body as untrusted (it may contain active
// <script>/HTML) — raw mode is opt-in for scrape_page only.
func (p *Pipeline) scrapeRaw(ctx context.Context, rawURL string, maxLength int) (*ScrapeResult, error) {
	if err := validateScrapeURL(rawURL); err != nil {
		return nil, validationError(rawURL, "", err, err.Error())
	}

	url := rawURL

	if !p.isDomainAllowed(url) {
		return nil, blockedError(url, "", nil, "domain not in allowed list")
	}

	var nativeRoute func() (*ScrapeResult, error)
	isDocRoute := isDocumentURL(url)
	switch {
	case isYouTubeURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeYouTube(ctx, url, maxLength) }
	case isTwitterURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeTwitter(ctx, url, maxLength) }
	case isHNURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeHN(ctx, url, maxLength) }
	case isBskyURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeBsky(ctx, url, maxLength) }
	case isGitHubContentURL(url):
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeGitHubContent(ctx, url, maxLength) }
	case isDocRoute:
		nativeRoute = func() (*ScrapeResult, error) { return p.scrapeDocument(ctx, url, maxLength) }
	}

	// A scrape carrying vault cookies (issue #241) must read the login-gated page
	// itself: the API-backed native routes would return the public view instead,
	// so only document downloads keep their route (they send the cookies too).
	if len(cookiesFrom(ctx)) > 0 && !isDocRoute {
		nativeRoute = nil
	}

	var result *ScrapeResult
	var err error
	if nativeRoute != nil {
		release, aerr := p.acquireTier(ctx, "")
		if aerr != nil {
			return nil, aerr
		}
		// The route's slot also covers any tiers it falls back to, which run one
		// at a time. Taking a second one deadlocks when the pool is full.
		outer := ctx
		ctx = context.WithValue(ctx, fastSlotHeld{}, true)
		result, err = nativeRoute()
		ctx = outer
		release()
		// Same document/HTML mismatch fallback as Scrape (#631).
		if isDocRoute && needsDocFallback(result, err) {
			result, err = p.tieredFallback(ctx, url, maxLength, 0, true)
			result, err = docFallbackResult(url, result, err)
		}
	} else {
		// tieredFallback acquires per-tier-attempt internally (#472).
		result, err = p.tieredFallback(ctx, url, maxLength, 0, true)
	}

	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, classifyRawError(err, url)
	}

	// Prefer the tier's pre-extraction bytes; fall back to Content for the
	// native routes above (document included — scrapeDocument has no raw-mode
	// path of its own) that never populate rawBody.
	if result.rawBody != "" {
		result.Content = result.rawBody
		result.Truncated = result.rawTruncated
		result.ContentType = result.rawContentType
	}
	result.Tier = "raw:" + result.Tier
	return result, nil
}

func (p *Pipeline) Close() {
	closeBrowserPool()
}

// ExtractLinks renders rawURL in the browser tier and returns all absolute URLs
// found in rendered <a href> elements. Returns nil when the browser is
// unavailable or the page produces no links. Safe to call on SPA pages — the
// browser executes JS before collecting hrefs.
func (p *Pipeline) ExtractLinks(ctx context.Context, rawURL string) []string {
	if err := validateScrapeURL(rawURL); err != nil {
		return nil
	}
	if !p.isDomainAllowed(rawURL) || !p.browserEnabled() || refuseFoundLink(ctx, rawURL) != nil {
		return nil
	}
	// Browser-tier slot, not the shared fast-tier one (#472) — this is a
	// go-rod render, same cost class as scrapeBrowser.
	release, aerr := p.acquireTier(ctx, "browser")
	if aerr != nil {
		return nil
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	bp := getBrowserPool(p.config.ChromePath, p.config.ChromeNoSandbox, p.config.BrowserStore, p.config.MaxBrowserConcurrency, p.config.BrowserIdleTimeout)
	browser := bp.acquire()
	defer bp.release()
	if browser == nil {
		return nil
	}

	if !listedURL(rawURL) {
		ctx = withoutPrivateHosts(ctx)
	}
	via, upstream, open, err := browserEgress(p.config.AllowPrivateIPs, rawURL)
	if err != nil {
		return nil
	}
	scope, done, err := bp.scopeFor(browser, scopeRoute{via, upstream}, p.config.IsolateBrowserScrapes)
	if err != nil {
		return nil
	}
	defer done()
	page, err := stealth.Page(scope)
	if err != nil {
		return nil
	}
	defer page.Close()
	page = page.Context(ctx)

	guard, err := p.guardPage(ctx, page, scopeRoute{via, upstream})
	if err != nil {
		return nil
	}
	defer guard.close()

	if err := page.Navigate(open); err != nil {
		return nil
	}

	waitTime := 1500 * time.Millisecond
	if isSPADomain(rawURL) {
		waitTime = 3 * time.Second
	}
	loadCtx, loadCancel := context.WithTimeout(ctx, waitTime)
	_ = page.Context(loadCtx).WaitLoad()
	loadCancel()
	stableCtx, stableCancel := context.WithTimeout(ctx, waitTime)
	_ = page.Context(stableCtx).WaitStable(waitTime / 3)
	stableCancel()

	links, _ := extractPageLinks(page)
	// A script may have tried to move the page somewhere blocked meanwhile.
	if guard.refusedPage(nil) {
		return nil
	}
	return links
}

// ChromeDisabled is the sentinel ChromePath value that turns the browser
// rendering tier off entirely (no auto-download, no detection). Useful for
// hardened/headless deployments and for deterministic tests.
const ChromeDisabled = "disabled"

// chromeDisabled is the unexported alias kept for internal use.
const chromeDisabled = ChromeDisabled

// browserEnabled reports whether the browser (go-rod) scraping tier should run.
// CHROME_PATH="disabled" forces it off; an explicit path forces it on; an empty
// path uses the installed browser, or a downloaded one where BrowserStore is set.
func (p *Pipeline) browserEnabled() bool {
	if p.config.ChromePath == chromeDisabled {
		return false
	}
	return p.config.ChromePath != "" || chromeAvailable() || p.config.BrowserStore != nil
}

// validateScrapeURL is the single boundary validator for all scrape entry
// points. It requires an http or https scheme and a non-empty host, rejecting
// file://, gopher://, ftp://, scheme-relative ("//host"), and host-less URLs.
func validateScrapeURL(rawURL string) error {
	return ValidateScrapeURL(rawURL)
}

// ValidateScrapeURL is the exported form of the boundary validator, shared by
// tools that take a user-supplied URL to fetch or archive (e.g. archive_source)
// so they reject obviously-bad input identically — without a divergent copy. It
// does NOT do a DNS/IP check; the SSRF-safe client validates resolved IPs at
// connect time.
func ValidateScrapeURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid URL: %v", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q (only http and https are allowed)", u.Scheme)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("URL has no host")
	}
	return nil
}

// hostnameMatches reports whether the host of rawURL equals domain or is a
// dot-bounded subdomain of it. It parses the URL and compares only the host,
// so "https://example.com.attacker.net/" does NOT match "example.com" and a
// query like "https://evil.com/?q=example.com" does NOT match either.
func hostnameMatches(rawURL, domain string) bool {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if domain == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	// Saved-login domains are stored in ASCII (punycode) form.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func (p *Pipeline) isDomainAllowed(url string) bool {
	if len(p.config.AllowedDomains) == 0 {
		return true
	}

	for _, domain := range p.config.AllowedDomains {
		if hostnameMatches(url, domain) {
			return true
		}
	}
	return false
}

func isYouTubeURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
	path := u.Path
	switch host {
	case "youtube.com", "m.youtube.com":
		return strings.HasPrefix(path, "/watch") ||
			strings.HasPrefix(path, "/embed") ||
			strings.HasPrefix(path, "/shorts/") ||
			strings.HasPrefix(path, "/live/") ||
			strings.HasPrefix(path, "/v/")
	case "youtu.be":
		return len(strings.TrimPrefix(path, "/")) > 0
	}
	return false
}

func isDocumentURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	lowerPath := strings.ToLower(u.Path)
	if strings.HasSuffix(lowerPath, ".pdf") ||
		strings.HasSuffix(lowerPath, ".docx") ||
		strings.HasSuffix(lowerPath, ".pptx") {
		return true
	}
	// arxiv serves PDFs under the /pdf/ path on its host.
	if hostnameMatches(rawURL, "arxiv.org") && strings.HasPrefix(lowerPath, "/pdf/") {
		return true
	}
	return false
}

var knownSPADomains = []string{
	"go.dev", "pkg.go.dev",
	"patents.google.com", "scholar.google.com", "news.google.com",
	"trends.google.com", "youtube.com",
	"linkedin.com", "facebook.com", "instagram.com",
	"medium.com", "dev.to",
	// Frontify-hosted brand portals are React SPAs; also match custom domains
	// that Frontify serves (brand.*.com pattern) via knownBrandPortalPaths.
	"frontify.com",
	"bsky.app", "tiktok.com", "threads.net",
}

func isSPADomain(rawURL string) bool {
	for _, domain := range knownSPADomains {
		if hostnameMatches(rawURL, domain) {
			return true
		}
	}
	// Brand portals on custom subdomains (brand.*, press.*, newsroom.*) are
	// typically Frontify/Figma/Bynder React SPAs served on company-owned hostnames
	// that do not appear in knownSPADomains. Treat them as SPAs so they get the
	// longer hydration wait in the browser tier.
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// F18: extended prefix list covers Frontify/Bynder SPA portals on app.*, portal.*,
	// design.*, and style.* subdomains. Omit media./cdn. (informational, not SPAs).
	for _, prefix := range []string{"brand.", "press.", "newsroom.", "brandbook.", "identity.", "app.", "portal.", "design.", "style."} {
		if strings.HasPrefix(host, prefix) {
			return true
		}
	}
	return false
}

func chromeAvailable() bool {
	bin := chrome.Installed()
	return bin != "" && fileExists(bin)
}

func fileExists(path string) bool {
	_, err := statFile(path)
	return err == nil
}

var statFile = func(path string) (any, error) {
	info, err := timeoutStat(path)
	return info, err
}

func timeoutStat(path string) (any, error) {
	type result struct {
		err error
	}
	ch := make(chan result, 1)
	go func() {
		_, err := os.Stat(path)
		ch <- result{err}
	}()
	select {
	case r := <-ch:
		return nil, r.err
	case <-time.After(100 * time.Millisecond):
		return nil, fmt.Errorf("stat timeout")
	}
}

// sanitizeTierError returns a clean, single-line description of a per-tier
// error for inclusion in the composite "no content extracted" detail string.
// Browser-tier errors can include multi-line V8 stack traces and JS runtime
// noise (e.g. ".apply is not a function" call stacks from page.Eval failures).
// We keep only the first line and cap it so it stays concise in the message.
func sanitizeTierError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	// Keep only the first line — V8 stack traces start after the first newline.
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	msg = strings.TrimSpace(msg)
	const maxLen = 120
	if len(msg) > maxLen {
		msg = truncateBytes(msg, maxLen) + "…"
	}
	return msg
}
