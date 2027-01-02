package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/cache"
	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/consent"
	"github.com/zoharbabin/web-researcher-mcp/internal/content"
	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
	"github.com/zoharbabin/web-researcher-mcp/internal/datasubject"
	"github.com/zoharbabin/web-researcher-mcp/internal/memory"
	"github.com/zoharbabin/web-researcher-mcp/internal/metrics"
	"github.com/zoharbabin/web-researcher-mcp/internal/persist"
	"github.com/zoharbabin/web-researcher-mcp/internal/ratelimit"
	"github.com/zoharbabin/web-researcher-mcp/internal/redisbackend"
	"github.com/zoharbabin/web-researcher-mcp/internal/resources"
	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
	"github.com/zoharbabin/web-researcher-mcp/internal/search"
	"github.com/zoharbabin/web-researcher-mcp/internal/server"
	"github.com/zoharbabin/web-researcher-mcp/internal/session"
	"github.com/zoharbabin/web-researcher-mcp/internal/tools"
	"github.com/zoharbabin/web-researcher-mcp/internal/useranalytics"
	"github.com/zoharbabin/web-researcher-mcp/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/singleflight"
)

var version = "dev"

func main() {
	// --version/-v prints the build version and exits, before any config load or
	// server startup. Installers (install.sh, bin/install.sh) rely on this to
	// skip re-downloading when the on-disk binary already matches the target
	// version; without it the version guard never matches and the plugin hook
	// reinstalls every session. Output is the bare version (no "v" prefix) on
	// stdout so a script can compare it directly.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version", "-v", "version":
			os.Stdout.WriteString(version + "\n")
			return
		}
	}

	// Before anything opens a connection or reads the certificate store.
	network := netenv.Init()

	cfg, err := config.Load()
	if err != nil {
		// Decision (g): config validation is fatal only in HTTP mode (Port>0),
		// where a misconfiguration is operationally significant. In STDIO mode we
		// log and continue so zero-config local use is never blocked by, e.g., a
		// missing Google key when DuckDuckGo can still serve as a fallback.
		slog.Error("configuration error", "err", err)
		if cfg.Port > 0 {
			os.Exit(1)
		}
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))
	slog.SetDefault(logger)

	// In the background: a slow proxy auto-config server must not delay the
	// MCP handshake. The first request waits for it if it is still running.
	go func() {
		st := network.Status()
		slog.Info("network settings", "proxy", st.Proxy, "extraCAFiles", st.ExtraCAFiles)
	}()

	for _, w := range cfg.Warnings {
		slog.Warn("configuration notice", "msg", w)
	}

	// A bad entry stops the server: running without the list, or with half of
	// it, would not be what the user asked for.
	if err := scraper.SetPrivateHosts(cfg.AllowPrivateHosts); err != nil {
		slog.Error("configuration error", "err", err)
		os.Exit(1)
	}

	// ── Redis gate (#42): the ONE place distributed state is decided ──────────
	// Iron-clad two-path isolation: Redis is constructed if and ONLY if HTTP
	// mode is active (Port>0) AND REDIS_URL is set. STDIO never reaches this
	// code. Fail-fast: an operator who set REDIS_URL opted into cross-pod
	// correctness, so an unreachable/misconfigured Redis is a fatal startup
	// error — never a silent fallback to per-pod memory (which would reintroduce
	// the N×-rate-limit bug). When redisBackends stays nil, every store below
	// uses its in-memory/disk path, byte-for-byte unchanged.
	var redisBackends *redisbackend.Backends
	if cfg.Port > 0 && cfg.RedisURL != "" {
		rb, rerr := redisbackend.Connect(context.Background(), redisbackend.Config{
			URL:                  cfg.RedisURL,
			EncryptionKey:        cfg.CacheEncryptionKey,
			EncryptionKeyPrev:    cfg.CacheEncryptionKeyPrev,
			SessionTTL:           cfg.SessionTTL,
			MaxSessionsPerTenant: 50,
		})
		if rerr != nil {
			logger.Error("REDIS_URL is set but Redis is unavailable; refusing to start in degraded per-pod mode", "err", rerr)
			os.Exit(1)
		}
		defer rb.Close()
		redisBackends = rb
		logger.Info("distributed state enabled", "backend", "redis")
	} else if cfg.RedisURL != "" {
		// REDIS_URL set without HTTP mode: surface it loudly rather than silently
		// ignoring — STDIO is single-process and has no use for distributed state.
		logger.Warn("REDIS_URL is set but the server is in STDIO mode (no PORT); Redis is not used", "hint", "set PORT to enable HTTP + distributed state")
	}

	hybridCache := cache.NewHybrid(cache.HybridConfig{
		Memory:         cache.MemoryConfig{MaxSizeMB: cfg.CacheMaxMemoryMB},
		Disk:           cache.DiskConfig{Dir: cfg.CacheDir, EncryptionKey: cfg.CacheEncryptionKey, EncryptionKeyPrev: cfg.CacheEncryptionKeyPrev, Version: version},
		RedisURL:       cfg.RedisURL,
		CacheIsolation: cfg.CacheIsolation,
	})
	defer hybridCache.Close()

	// L2 shared cache tier: cross-pod cache fan-out when Redis is enabled.
	if redisBackends != nil {
		hybridCache.WithSharedLayer(redisBackends.SharedCache())
	}

	var cacheStore cache.Cache = hybridCache
	if cfg.CacheIsolation == "tenant" {
		cacheStore = cache.NewTenantAware(hybridCache, auth.TenantIDFromContext)
		logger.Info("cache isolation enabled", "mode", "per-tenant")
	}

	// Construct the single persist.Store shared by auth token revocation (H2) and
	// rate-limit daily-quota persistence (H7). When a CACHE_ENCRYPTION_KEY is set
	// it is disk-backed (encrypted, survives restarts) under a sibling directory
	// of the cache; otherwise it falls back to pure in-memory, preserving the
	// zero-config behavior. A disk-store construction error degrades to memory
	// rather than failing startup.
	var persistStore persist.Store
	switch {
	case redisBackends != nil:
		// Distributed: token revocation + daily quota shared across pods,
		// encrypted at rest in Redis (parity with disk).
		persistStore = redisBackends.PersistStore()
		logger.Info("persist store initialized", "backend", "redis")
	case cfg.CacheEncryptionKey != "":
		ds, perr := persist.NewDiskStore(
			filepath.Join(cfg.CacheDir, "persist"),
			cfg.CacheEncryptionKey,
			cfg.CacheEncryptionKeyPrev,
		)
		if perr != nil {
			logger.Warn("persist disk store unavailable, using in-memory", "err", perr)
			persistStore = persist.NewMemoryStore()
		} else {
			persistStore = ds
			logger.Info("persist store initialized", "backend", "encrypted-disk")
		}
	default:
		persistStore = persist.NewMemoryStore()
	}

	// Consent subsystem (#89): record-verify-honor for regulated features. It is
	// a no-op (grants nothing, stores nothing) unless at least one consent-gated
	// feature (#88/#92/#96) is enabled — no standalone CONSENT_ENABLED knob.
	var consentManager consent.Manager = consent.NewNoop()
	if cfg.Features.RegulatedEnabled() {
		consentManager = consent.NewStoreManager(persistStore)
		logger.Info("consent subsystem active", "reason", "regulated feature enabled")
	}

	// Data-subject rights registry (#85): every per-user/per-tenant store
	// registers an Exporter/Eraser here so GDPR access/erasure reaches it.
	// Sessions register unconditionally (tenant-scoped); regulated stores
	// register when enabled.
	dataSubjects := datasubject.NewRegistry()

	// Per-user analytics (#92): consent-gated, off by default. A non-Noop
	// recorder is wired only when USER_ANALYTICS_ENABLED; it registers into the
	// data-subject registry so its data is exportable + erasable.
	var userAnalytics useranalytics.Recorder = useranalytics.NewNoop()
	if cfg.Features.UserAnalytics {
		sr := useranalytics.NewStoreRecorder(persistStore)
		userAnalytics = sr
		dataSubjects.Register("user_analytics", useranalytics.AsDataSubject(sr), useranalytics.AsDataSubject(sr))
		logger.Info("user-level analytics enabled", "consent", "required")
	}

	// Long-term memory (#88): consent-gated, off by default, retention-bounded.
	// A non-Noop store registers into the data-subject registry for export/erase.
	var memoryStore memory.Store = memory.NewNoop()
	if cfg.Features.Memory {
		ms := memory.NewStore(persistStore, cfg.Features.MemoryRetention)
		memoryStore = ms
		dataSubjects.Register("memory", memory.AsDataSubject(ms), memory.AsDataSubject(ms))
		logger.Info("long-term memory enabled", "consent", "required", "retention", cfg.Features.MemoryRetention)
	}

	// Shared workspaces (#96): host owns membership, server enforces the data
	// plane + isolation. Off by default. A non-Noop store registers a
	// per-contributor Exporter/Eraser into the data-subject registry.
	var workspaceStore workspace.Store = workspace.NewNoop()
	if cfg.Features.Workspaces {
		ws := workspace.NewStore(persistStore, cfg.Features.WorkspaceTTL)
		workspaceStore = ws
		dataSubjects.Register("workspace_contributions", workspace.AsDataSubject(ws), workspace.AsDataSubject(ws))
		logger.Info("shared workspaces enabled", "consent", "required", "membership", "host-managed")
	}

	// Saved query monitoring (#273): consent-gated, off by default. Backed by
	// the shared persistStore (already covered by the /admin/data export/erasure
	// path); no dedicated per-tool Exporter/Eraser is registered — a documented
	// gap the issue explicitly allows deferring to a follow-up.
	var monitorStore persist.Store
	if cfg.Features.Monitoring {
		monitorStore = persistStore
		logger.Info("query monitoring enabled", "consent", "required", "ttl", cfg.Features.MonitoringTTL)
	}

	// Cookie vault (#241): opt-in, consent-gated (session_capture). It has its
	// own encrypted disk store under its own key, separate from the shared
	// persistStore, so a leak of CACHE_ENCRYPTION_KEY does not expose logins.
	// Encryption is mandatory: a store failure disables the feature rather
	// than falling back to plaintext or memory.
	var cookieVault cookievault.Store
	var cookieCapturer *cookievault.Capturer
	var profileStore *cookievault.ProfileStore
	if cfg.Features.CookieVault {
		kv, kerr := persist.NewDiskStore(filepath.Join(cfg.CacheDir, "cookievault"), cfg.CookieVaultKey, "")
		if kerr != nil {
			logger.Error("cookie vault disabled: encrypted store unavailable", "err", kerr)
		} else {
			cv := cookievault.NewPersistStore(kv, cfg.CookieVaultTTL)
			cookieVault = cv
			dataSubjects.Register("cookie_vault", cookievault.AsDataSubject(cv), cookievault.AsDataSubject(cv))
			// Saved browser profiles (issue #775): same key and consent as the vault,
			// own encrypted store, own TTL.
			ps, perr := cookievault.NewProfileStore(filepath.Join(cfg.CacheDir, "profiles"), cfg.CookieVaultKey, cfg.CookieVaultProfileTTL)
			if perr == nil {
				ps.WithMaxTotalBytes(int64(cfg.CookieVaultProfileMaxTotalMB) << 20)
			}
			if perr != nil {
				logger.Error("saved browser profiles disabled: encrypted store unavailable", "err", perr)
			} else {
				profileStore = ps
				dataSubjects.Register("cookie_vault_profiles", cookievault.AsProfileDataSubject(ps), cookievault.AsProfileDataSubject(ps))
			}
			// The login window needs a display on the machine running the server, so
			// HTTP mode opens it only when the operator sets COOKIE_CAPTURE_IN_HTTP.
			// Reading the user's own running browser is STDIO only: over HTTP the
			// browser would be the server's, not the caller's.
			if (cfg.Port == 0 || cfg.CookieCaptureInHTTP) && cfg.ChromePath != "disabled" {
				allowPrivate := cfg.AllowPrivateIPs
				cookieCapturer = cookievault.NewCapturer(
					cookievault.NewRodDriver(cfg.ChromePath).WithNoSandbox(cfg.ChromeNoSandbox).WithStore(browserStore(cfg)),
					func(ctx context.Context, host string) error { return scraper.ValidateTarget(ctx, host, allowPrivate) },
					cfg.MaxConcurrentCaptures, cfg.CookieCaptureTimeout).
					WithProfiles(profileStore)
				if cfg.Port == 0 {
					cookieCapturer.WithAttacher(cookievault.NewRodAttacher(time.Minute))
				}
			}
			logger.Info("cookie vault enabled", "consent", "required", "ttl", cfg.CookieVaultTTL, "capture", cookieCapturer != nil, "profiles", profileStore != nil)
		}
	}

	metricsCollector := metrics.NewCollectorWithMaxTenants(cfg.MetricsMaxTenants)
	rateLimiter := ratelimit.NewWithStore(cfg.RateLimit, persistStore)
	if redisBackends != nil {
		// Atomic cross-pod daily quota: N pods share one limit (#42).
		rateLimiter = rateLimiter.WithDailyIncrementer(redisBackends.PersistStore())
		// Expose fallback-to-per-pod occurrences (transient Redis errors) as a
		// Prometheus counter so silent cross-pod quota degradation is alertable (#470).
		metricsCollector.RegisterRateLimitFallback(rateLimiter)
	}
	// circuitDefaults (#468) is the operator-configured breaker threshold/timeout
	// (CIRCUIT_FAILURE_THRESHOLD / CIRCUIT_RESET_TIMEOUT_SECONDS), applied to every
	// breaker minted below and threaded into search.Deps.Circuit so every
	// Available*Providers constructor picks it up too. The Router keeps its own
	// distinct fast-trip/fast-reset tuning (routerBreakerConfig in router.go) for
	// live per-request fallback ordering. A site with a genuinely different need
	// (e.g. Monarch's longer reset for its documented multi-minute KG-rebuild
	// outages) overrides inline instead.
	circuitDefaults := circuit.Config{
		FailureThreshold: cfg.Circuit.FailureThreshold,
		ResetTimeout:     cfg.Circuit.ResetTimeoutSecs,
		// A VPN, proxy or certificate change forgets earlier failures.
		Epoch: network.Generation,
	}
	searchBreaker := circuit.New(circuitDefaults)

	// Bundled lenses load from the embedded copy FIRST, so they are always present
	// regardless of CWD or install method (uvx/pip wheel, `go install`, a bare
	// binary) — lenses are the core differentiator and must never silently vanish.
	if err := search.GetLensRegistry().LoadEmbedded(); err != nil {
		logger.Warn("failed to load embedded search lenses", "err", err)
	}
	// Then overlay an on-disk lenses/ dir when present (packaged installs ship one
	// under the binary and let operators edit it). Absence is normal for
	// CWD-independent installs — the embedded set already covered it, so a missing
	// dir is silent; only a malformed file present on disk is worth a warning.
	if _, statErr := os.Stat("lenses"); statErr == nil {
		if err := search.GetLensRegistry().LoadFromDir("lenses"); err != nil {
			logger.Warn("failed to load on-disk search lenses", "err", err)
		}
	}
	// Custom lenses (#164): an operator-supplied directory of additional lens
	// JSON files (CUSTOM_LENSES_PATH), loaded AFTER the bundled set so a custom
	// lens can extend or override a bundled one (last write wins). Each file is
	// schema-validated; an invalid lens is a hard error here (HTTP mode) so a
	// typo'd governance lens never silently fails to restrict a search.
	if cfg.Search.CustomLensesPath != "" {
		if err := search.GetLensRegistry().LoadFromDir(cfg.Search.CustomLensesPath); err != nil {
			if cfg.Port > 0 {
				logger.Error("failed to load custom lenses", "path", cfg.Search.CustomLensesPath, "err", err)
				os.Exit(1)
			}
			logger.Warn("failed to load custom lenses", "path", cfg.Search.CustomLensesPath, "err", err)
		} else {
			logger.Info("custom lenses loaded", "path", cfg.Search.CustomLensesPath)
		}
	}

	searchDeps := search.Deps{
		HTTPClient: scraper.NewSSRFSafeClient(cfg.AllowPrivateIPs),
		Breaker:    searchBreaker,
		Circuit:    circuitDefaults,
	}

	patentCfg := search.PatentProviderConfig{
		USPTOAPIKey:       cfg.Search.USPTOAPIKey,
		EPOConsumerKey:    cfg.Search.EPOConsumerKey,
		EPOConsumerSecret: cfg.Search.EPOConsumerSecret,
		LensAPIToken:      cfg.Search.LensAPIToken,
		SearchAPIKey:      cfg.Search.SearchAPIKey,
	}
	patentProviders := search.AvailablePatentProviders(patentCfg, searchDeps)

	academicCfg := search.AcademicProviderConfig{
		OpenAlexEmail:         cfg.Search.OpenAlexEmail,
		CrossRefEmail:         cfg.Search.CrossRefEmail,
		ExaAPIKey:             cfg.Search.ExaAPIKey,
		SemanticScholarAPIKey: cfg.Search.SemanticScholarAPIKey,
		PubMedAPIKey:          cfg.Search.PubMedAPIKey,
		PubMedEmail:           cfg.Search.PubMedEmail,
		COREAPIKey:            cfg.Search.COREAPIKey,
		ScholarAPIKey:         cfg.Search.ScholarAPIKey,
	}
	academicProviders := search.AvailableAcademicProviders(academicCfg, searchDeps)

	// Structured-domain providers (v1.19.0): SEC EDGAR (filings), CourtListener
	// (case law), FRED (economic data). Each map is empty unless configured, in
	// which case its tool registers. EDGAR needs a contact UA; CourtListener
	// works keyless; FRED needs a key.
	filingProviders := search.AvailableFilingProviders(search.FilingProviderConfig{
		EDGARUserAgent: edgarUserAgent(cfg.Search.EDGARContactEmail),
	}, searchDeps)
	caseProviders := search.AvailableCaseProviders(search.CaseProviderConfig{
		CourtListenerToken: cfg.Search.CourtListenerToken,
	}, searchDeps)
	econProviders := search.AvailableEconProviders(search.EconProviderConfig{
		FREDAPIKey: cfg.Search.FREDAPIKey,
	}, searchDeps)
	// Clinical trials (ClinicalTrials.gov, #165): keyless, so always built —
	// clinical_search is part of the default tool surface.
	trialProviders := search.AvailableTrialProviders(searchDeps)
	// Awesome lists (ecosyste.ms, #375): keyless, so always built —
	// awesome_list_search is part of the default tool surface. An optional
	// contact email opts into the "polite pool" (verified rate-limit
	// increase); the optional API key is a no-op on ecosyste.ms's Free plan
	// (only paid plans activate key auth) but sent for forward compatibility.
	awesomeListProviders := search.AvailableAwesomeListProviders(search.AwesomeListProviderConfig{
		EcosystemsAPIKey: cfg.Search.EcosystemsAPIKey,
		EcosystemsEmail:  cfg.Search.EcosystemsEmail,
		GitHubToken:      cfg.Search.GitHubToken,
	}, searchDeps)

	// Local place search (#259): Brave Local Search API. Requires BRAVE_API_KEY;
	// local_search is registered only when the key is present.
	localProviders := search.AvailableLocalProviders(cfg.Search.BraveAPIKey, searchDeps)

	// Monarch Initiative biomedical knowledge graph (#318): keyless, so always
	// built — monarch_search is part of the default tool surface.
	monarchProviders := search.AvailableMonarchProviders(searchDeps)

	// LLM Context (#257): Brave's /res/v1/llm/context endpoint for server-side
	// provenance-rich context assembly. Requires BRAVE_API_KEY and a Brave Data
	// for AI plan that includes the endpoint; search_and_scrape uses it when
	// available and falls through to normal scraping on failure or empty result.
	contextProviders := search.AvailableContextProviders(cfg.Search.BraveAPIKey, searchDeps)

	// Open-access enrichment (#45): resolves DOI-bearing academic results to OA
	// PDFs via Unpaywall. nil when no email is configured — enrichment is then a
	// no-op. Its own breaker isolates failures from the academic providers.
	var oaResolver search.OAResolver
	if r := search.NewUnpaywallResolver(cfg.Search.UnpaywallEmail, search.Deps{
		HTTPClient: searchDeps.HTTPClient,
		Breaker:    circuit.New(circuitDefaults),
	}); r != nil {
		oaResolver = r
	}

	// Retraction integrity enrichment (#156): flags DOI-bearing academic /
	// citation results as retracted/corrected via Crossref's merged Retraction
	// Watch + publisher data. Keyless, so always constructed; the CrossRef email
	// (reused) lands requests in Crossref's faster polite pool. Its own breaker
	// isolates failures from the academic providers; enrichment is best-effort.
	retractionResolver := search.NewCrossrefRetractionResolver(cfg.Search.CrossRefEmail, search.Deps{
		HTTPClient: searchDeps.HTTPClient,
		Breaker:    circuit.New(circuitDefaults),
	})

	// Authoritative DOI existence check (#226): the doi.org handle API confirms a
	// DOI is registered with ANY agency (Crossref, DataCite/arXiv, mEDRA…), so
	// verify_citation can affirm a real arXiv preprint DOI that Crossref 404s and
	// OpenAlex no longer indexes — while still reporting a fabricated DOI as
	// nonexistent. Keyless, own breaker, best-effort.
	doiRegistry := search.NewHandleDOIRegistry(search.Deps{
		HTTPClient: searchDeps.HTTPClient,
		Breaker:    circuit.New(circuitDefaults),
	})

	// Corporate ownership enrichment (#248): when verify_recommendation's lexical
	// self-promotion check finds nothing, a Wikidata P749 ("parent organization")
	// lookup checks whether the domain's brand is a subsidiary of a distinct
	// corporate parent. Keyless, so always constructed; own breaker isolates
	// failures; enrichment is best-effort and fail-open.
	wikidataResolver := search.NewWikidataOwnershipResolver(search.Deps{
		HTTPClient: searchDeps.HTTPClient,
		Breaker:    circuit.New(circuitDefaults),
	})

	// OSINT recon enrichment (#323): Certificate Transparency log lookups (crt.sh)
	// and Wayback CDX historical URL inventories, both keyless so always
	// constructed. Own breakers isolate failures from every other subsystem;
	// company_recon degrades gracefully (per-phase soft failure) if either 5xxs.
	// Both crt.sh and Wayback CDX have documented p50-p99 latency (30-60s+)
	// that regularly exceeds the 30s shared SSRF client timeout, so both get
	// the same dedicated longer-timeout client rather than starving on
	// searchDeps.HTTPClient's deadline (#592 — ct_logs originally lacked the
	// treatment archives had).
	ctLogResolver := search.NewCrtShResolver(search.Deps{
		HTTPClient: osintClient(cfg.AllowPrivateIPs),
		Breaker:    circuit.New(circuitDefaults),
	})
	archiveResolver := search.NewWaybackCDXResolver(search.Deps{
		HTTPClient: osintClient(cfg.AllowPrivateIPs),
		Breaker:    circuit.New(circuitDefaults),
	})

	// Link verifier (#157): SSRF-safe liveness + Wayback archive fallback for the
	// opt-in verify_links flag on research_export and for verify_citation. Honors
	// the same private-IP posture as the scrape pipeline. Optional IA Save-Page-Now
	// credentials (#196) raise archive_source's capture reliability; keyless works.
	linkVerifier := scraper.NewLinkVerifier(scraper.LinkVerifierConfig{
		AllowPrivateIPs: cfg.AllowPrivateIPs,
		IAAccessKey:     cfg.Search.IAAccessKey,
		IASecretKey:     cfg.Search.IASecretKey,
	})

	allProviders := search.AvailableProviders(cfg.Search, searchDeps)

	var searchProvider search.Provider
	if cfg.Search.Routing != "" {
		routingCfg, routeErr := search.ParseRoutingConfig(cfg.Search.Routing)
		if routeErr != nil {
			logger.Error("invalid SEARCH_ROUTING", "err", routeErr)
			os.Exit(1)
		}
		if len(allProviders) == 0 {
			logger.Error("no search providers available for routing")
			os.Exit(1)
		}
		searchProvider = search.NewRouter(allProviders, search.RouterConfig{
			Epoch:             network.Generation,
			Routing:           routingCfg,
			Logger:            logger,
			PatentProviders:   patentProviders,
			AcademicProviders: academicProviders,
			ThinThreshold:     cfg.Search.ThinThreshold,
		})
		logger.Info("search router initialized", "providers", len(allProviders),
			"patentProviders", len(patentProviders),
			"academicProviders", len(academicProviders), "routing", cfg.Search.Routing)
	} else {
		searchProvider = search.NewProvider(cfg.Search, searchDeps)
		if notice := search.GoogleNotice(cfg.Search, time.Now()); notice != "" {
			logger.Warn(notice)
		}
		logger.Info("search provider initialized", "provider", searchProvider.Name(),
			"patentProviders", len(patentProviders),
			"academicProviders", len(academicProviders),
			"availableProviders", len(allProviders))
	}

	scraperPipeline := scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency:          cfg.MaxScrapeConcurrency,
		MaxBrowserConcurrency:   cfg.MaxBrowserConcurrency,         // separate, smaller pool for the slow browser tier (#472)
		MaxConcurrencyPerTenant: cfg.MaxScrapeConcurrencyPerTenant, // per-tenant fair-share ceiling (#463)
		AllowPrivateIPs:         cfg.AllowPrivateIPs,
		IsolateBrowserScrapes:   cfg.Port > 0, // over HTTP, callers must not share cookies
		AllowedDomains:          cfg.AllowedDomains,
		ChromePath:              cfg.ChromePath,
		ChromeNoSandbox:         cfg.ChromeNoSandbox,
		BrowserStore:            browserStore(cfg),
		BrowserIdleTimeout:      cfg.BrowserIdleTimeout, // auto-close idle Chromium process (#460)
		ExaAPIKey:               cfg.Search.ExaAPIKey,   // enables the paid Exa /contents fallback tier
		JinaAPIKey:              cfg.Search.JinaAPIKey,  // raises the keyless Jina Reader tier's rate limit
		JinaDisabled:            cfg.JinaDisabled,       // JINA_READER_DISABLED: opt out of the Jina Reader tier entirely
		TotalTimeout:            cfg.ScrapeTotalTimeout, // SCRAPE_TOTAL_TIMEOUT: one deadline for a whole scrape call (#853)
		MaxHTMLBytes:            cfg.MaxHTMLBytes,
		MaxDocumentBytes:        cfg.MaxDocumentBytes,
		GitHubToken:             cfg.Search.GitHubToken, // raises GitHub's unauth rate limit for native README/blob/gist routing (#395)
	})
	defer scraperPipeline.Close()

	contentProcessor := content.NewProcessor()

	// Session manager: Redis-backed (sessions survive pod restarts and are shared
	// across pods) when distributed state is enabled, else the in-memory +
	// encrypted-disk manager. Both satisfy session.Manager identically.
	var sessionManager session.Manager
	if redisBackends != nil {
		sessionManager = redisBackends.SessionManager()
		logger.Info("session manager initialized", "backend", "redis")
	} else {
		mm, err := session.NewManager(session.Config{
			MaxSessions:        50,
			MaxStepsPerSession: cfg.SessionMaxSteps,
			SessionTTL:         cfg.SessionTTL,
			DataDir:            cfg.SessionDataDir,
			EncryptionKey:      cfg.CacheEncryptionKey,
			EncryptionKeyPrev:  cfg.CacheEncryptionKeyPrev,
			RedisURL:           cfg.RedisURL,
		})
		if err != nil {
			logger.Error("failed to create session manager", "err", err)
			os.Exit(1)
		}
		sessionManager = mm
	}
	defer sessionManager.Close()

	// Sessions are tenant-scoped personal data → register them for data-subject
	// access/erasure (#85). Regulated per-user stores register here too when on.
	dataSubjects.Register("sessions", session.AsDataSubject(sessionManager), session.AsDataSubject(sessionManager))

	var auditor audit.Auditor
	if cfg.Audit.Enabled {
		al, err := audit.NewLogger(audit.Config{
			Enabled:            true,
			OutputPath:         cfg.Audit.OutputPath,
			BufferSize:         cfg.Audit.BufferSize,
			IncludeRequestBody: cfg.Audit.IncludeRequestBody,
			WebhookURL:         cfg.Audit.WebhookURL,
		})
		if err != nil {
			logger.Error("failed to create audit logger", "err", err)
			os.Exit(1)
		}
		auditor = al
		// Expose audit-pipeline loss (dropped/spilled/rotations) as Prometheus
		// counters so backpressure loss is alertable (ASI07).
		metricsCollector.RegisterAuditLoss(al)
	} else {
		auditor = audit.NewNoop()
	}
	defer auditor.Close()

	// research_panel cost tracking (#303) is entirely opt-in (registry.go's
	// documented contract: nil ResearchPanelCost ⇒ every guard is a no-op) —
	// only construct the guard when an operator actually set a cost env var,
	// so deps.ResearchPanelCost stays nil in zero-config deployments. A
	// malformed RESEARCH_PANEL_PRICE_TABLE_PATH fails closed: cost tracking is
	// disabled entirely (caps included) rather than left silently ineffective
	// with every estimate at $0.
	var panelCostGuard *tools.PanelCostGuard
	rpc := cfg.ResearchPanel
	if rpc.PriceTablePath != "" || rpc.MaxCallCostUSD > 0 || rpc.MaxDailyCostUSD > 0 || rpc.ConfirmAboveCostUSD > 0 || rpc.DryRun {
		guard, pcgErr := tools.NewPanelCostGuard(rpc, persistStore)
		if pcgErr != nil {
			logger.Error("research_panel cost tracking disabled: price table failed to load", "path", rpc.PriceTablePath, "err", pcgErr)
		} else {
			panelCostGuard = guard
		}
	}

	mrtrSigner, randomKey := tools.NewStateSigner(cfg.MRTRStateKey)
	if randomKey && cfg.Port > 0 && cfg.ResearchPanel.ConfirmAboveCostUSD > 0 {
		logger.Warn("MRTR_STATE_KEY is not set: confirmation prompts use a per-process key, so a retry that reaches another pod fails. Set MRTR_STATE_KEY on multi-pod deployments")
	}

	toolDeps := tools.Dependencies{
		MRTRSigner:                mrtrSigner,
		Cache:                     cacheStore,
		Search:                    searchProvider,
		SearchProviders:           allProviders,
		PatentProviders:           patentProviders,
		AcademicProviders:         academicProviders,
		FilingProviders:           filingProviders,
		CaseProviders:             caseProviders,
		EconProviders:             econProviders,
		TrialProviders:            trialProviders,
		AwesomeListProviders:      awesomeListProviders,
		LocalProviders:            localProviders,
		MonarchProviders:          monarchProviders,
		ContextProviders:          contextProviders,
		OAResolver:                oaResolver,
		RetractionResolver:        retractionResolver,
		DOIRegistry:               doiRegistry,
		WikidataOwnershipResolver: wikidataResolver,
		LinkVerifier:              linkVerifier,
		Scraper:                   scraperPipeline,
		Content:                   contentProcessor,
		Sessions:                  sessionManager,
		Metrics:                   metricsCollector,
		Auditor:                   auditor,
		Logger:                    logger,
		Features: tools.Features{
			SourceRecommendations: cfg.Features.SourceRecommendations,
			GenerativeUI:          cfg.Features.GenerativeUI,
		},
		Consent:                consentManager,
		CookieVault:            cookieVault,
		CookieCapturer:         cookieCapturer,
		ProfileStore:           profileStore,
		UserAnalytics:          userAnalytics,
		Memory:                 memoryStore,
		Workspaces:             workspaceStore,
		Monitor:                monitorStore,
		BrandFetchAPIKey:       cfg.Search.BrandFetchAPIKey,
		BrandFetchClientID:     cfg.Search.BrandFetchClientID,
		CTLogResolver:          ctLogResolver,
		ArchiveResolver:        archiveResolver,
		ResearchPanelProviders: tools.AvailableModelProviders(cfg.ResearchPanel, cfg.AllowPrivateIPs),
		ResearchPanelCost:      panelCostGuard,
		Singleflight:           &singleflight.Group{},
	}

	// Completion suppliers (#193): the live value sets the server can autocomplete
	// for prompt arguments. Closures so they reflect the current lens registry and
	// the provider maps built above, without resources importing search/tools.
	completionSuppliers := resources.CompletionSuppliers{
		Lenses:    func() []string { return search.GetLensRegistry().List() },
		Providers: func() []string { return completionProviderNames(toolDeps) },
	}

	srv := server.New(server.Config{
		Name:              "web-researcher-mcp",
		Version:           version,
		Logger:            logger,
		CompletionHandler: resources.NewCompletionHandler(completionSuppliers),
		SetCacheable:      resources.CacheHints,
	})

	tools.RegisterAll(srv.MCP(), toolDeps)

	var providerInfos []resources.ProviderInfo
	for name := range allProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "web"})
	}
	for name := range patentProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "patent"})
	}
	for name := range academicProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "academic"})
	}
	// Structured-domain + synthesis providers — so an operator can see every
	// configured provider (incl. the keyless econ/legal/clinical ones) in
	// stats://providers, not just web/patent/academic.
	for name := range filingProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "filing"})
	}
	for name := range caseProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "legal"})
	}
	for name := range econProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "econ"})
	}
	for name := range trialProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "clinical"})
	}
	for name := range awesomeListProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "awesome"})
	}
	for name := range localProviders {
		providerInfos = append(providerInfos, resources.ProviderInfo{Name: name, Type: "local"})
	}
	// Live provider/breaker health for diagnostics://health (#81) is available
	// only when a multi-provider Router is in play; a single configured provider
	// has no breaker ladder to observe. routerHealth adapts the Router's typed
	// snapshot to the resources.HealthProvider interface (Health() any).
	var healthProvider resources.HealthProvider
	if router, ok := searchProvider.(*search.Router); ok {
		healthProvider = routerHealth{router}
	}
	// Proxy and certificate paths belong to the machine's owner, so only the
	// local server reports them.
	if cfg.Port == 0 {
		healthProvider = localHealth{healthProvider}
	}

	// Build the lens catalog snapshot for lenses://catalog (#197). The registry
	// is fully populated at this point (embedded + on-disk + custom overlays).
	lensRegistry := search.GetLensRegistry()
	var lensInfos []resources.LensInfo
	for _, name := range lensRegistry.List() {
		if l, ok := lensRegistry.Get(name); ok {
			lensInfos = append(lensInfos, resources.LensInfo{
				Name:        l.Name,
				Description: l.Description,
				DomainCount: len(l.Domains),
				HasCX:       l.CX != "",
			})
		}
	}

	// research_panel not configured (no providers) leaves ResearchPanelCost
	// nil, which resources.RegisterAll's PanelSpendProvider param accepts —
	// diagnostics://panel/spend then reports "configured": false.
	var panelSpendProvider resources.PanelSpendProvider
	if toolDeps.ResearchPanelCost != nil {
		panelSpendProvider = toolDeps.ResearchPanelCost
	}
	resources.RegisterAll(srv.MCP(), metricsCollector, sessionManager, rateLimiter, providerInfos, healthProvider, lensInfos, panelSpendProvider)

	// STDIO single-user identity (opt-in). When STDIO_USER_ID is set (only ever
	// populated in STDIO mode — see config.Load), two things happen:
	//
	//  (a) Startup consent auto-grant — grant-only-if-absent. STDIO has no OAuth,
	//      so the operator setting STDIO_USER_ID IS the subject asserting their
	//      own identity; we pre-grant consent for the per-user regulated features
	//      that are enabled (memory, analytics — NEVER workspace, which is
	//      membership-scoped and host-owned). The Query-before-Record guard is
	//      mandatory: consent.Record OVERWRITES, and a withdrawal is stored as a
	//      Granted=false record — so re-granting unconditionally on every restart
	//      would silently resurrect a withdrawn consent. We therefore grant ONLY
	//      when NO record of any kind exists, leaving granted/withdrawn records
	//      untouched. Each grant emits an audited consent.grant event.
	//
	//  (b) Identity injection middleware (registered just below) — fills
	//      tenant=default/user=<STDIO_USER_ID> into request context, but only
	//      when identity is absent (set-if-anonymous), so HTTP (where Wrap sets a
	//      real user first) is byte-identical and unaffected.
	if cfg.StdioUserID != "" {
		if cfg.Features.RegulatedEnabled() {
			grantStdioConsent(context.Background(), cfg, consentManager, auditor, logger)
		}

		uid := cfg.StdioUserID
		srv.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(reqCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				// Set-if-absent: only fill identity when none is present (STDIO).
				// On HTTP, Wrap has already set a concrete user, so this is a no-op.
				if auth.UserIDFromContext(reqCtx) == "anonymous" {
					reqCtx = auth.WithIdentity(reqCtx, "default", uid)
				}
				return next(reqCtx, method, req)
			}
		})
		logger.Info("stdio identity active", "user", uid, "tenant", "default")
	}

	// Denial-of-wallet backstop (ASI06): an OPTIONAL in-process per-(tenant,user)
	// daily tool-call ceiling. Registered UNCONDITIONALLY (STDIO + HTTP) because
	// the HTTP rate limiter doesn't run in STDIO. Off unless MAX_CALLS_PER_DAY>0,
	// so the default zero-config path is unchanged.
	if guard := tools.NewDailyCallGuard(cfg.RateLimit.MaxCallsPerDay); guard.Enabled() {
		srv.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(reqCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/call" {
					if !guard.Allow(auth.TenantIDFromContext(reqCtx), auth.UserIDFromContext(reqCtx), time.Now().UTC()) {
						ev := audit.NewEvent("tool_call", auth.TenantIDFromContext(reqCtx), auth.UserIDFromContext(reqCtx))
						ev.Success = false
						ev.ErrorCode = "daily_call_limit"
						ev.SourceIP = auth.SourceIPFromContext(reqCtx)
						if rid := auth.RequestIDFromContext(reqCtx); rid != "" {
							ev.RequestID = rid
						}
						if params, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
							ev.ToolName = params.Name
						}
						auditor.Log(ev)
						res := &mcp.CallToolResult{IsError: true}
						res.Content = []mcp.Content{&mcp.TextContent{Text: "daily call limit reached for this user; try again after the UTC day rolls over"}}
						return res, nil
					}
				}
				return next(reqCtx, method, req)
			}
		})
		logger.Info("daily call ceiling enabled", "max_calls_per_day", cfg.RateLimit.MaxCallsPerDay)
	}

	ctx, cancel := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if cfg.Port > 0 {
		// Attach the auditor so 401s emit auth.failure events (token spray /
		// admin-key guessing become detectable). Nil-safe.
		authMw := auth.NewMiddlewareWithStore(cfg.OAuth, persistStore).WithAuditor(auditor)

		// Scope gate (C4): a server-side receiving middleware that enforces OAuth
		// scopes on tools/call. Registered ONLY in HTTP mode so the STDIO path is
		// 100% unchanged. The policy lives in auth.EnforceScopes (permissive by
		// default; fail-closed only on a present-but-insufficient scope claim).
		// A denial is returned as a CallToolResult with IsError=true so the LLM
		// can see and self-correct, not as a protocol-level error.
		srv.MCP().AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(reqCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/call" {
					if params, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
						scopes := auth.ScopesFromContext(reqCtx)
						if err := authMw.EnforceScopes(scopes, params.Name); err != nil {
							// Authorization denial (insufficient scope) — audit it
							// for accountability, alongside the 401 authn failures.
							ev := audit.NewEvent("auth.failure", auth.TenantIDFromContext(reqCtx), auth.UserIDFromContext(reqCtx))
							ev.Success = false
							ev.ErrorCode = "insufficient_scope"
							ev.ToolName = params.Name
							ev.SourceIP = auth.SourceIPFromContext(reqCtx)
							if rid := auth.RequestIDFromContext(reqCtx); rid != "" {
								ev.RequestID = rid
							}
							auditor.Log(ev)
							res := &mcp.CallToolResult{IsError: true}
							res.Content = []mcp.Content{&mcp.TextContent{Text: "access denied: " + err.Error()}}
							return res, nil
						}
					}
				}
				return next(reqCtx, method, req)
			}
		})

		httpCfg := server.HTTPConfig{
			Port:              cfg.Port,
			BindAddr:          cfg.BindAddr,
			Version:           version,
			PublicURL:         cfg.CanonicalPublicURL(),
			Auth:              authMw,
			RateLimiter:       rateLimiter,
			AllowedOrigins:    cfg.AllowedOrigins,
			CORSStrict:        cfg.CORSStrict,
			Metrics:           metricsCollector,
			AdminKey:          cfg.AdminAPIKey,
			AdminKeyPrev:      cfg.AdminAPIKeyPrev,
			Cache:             cacheStore,
			Sessions:          sessionManager,
			DataSubjects:      dataSubjects,
			Consent:           consentManager,
			Workspaces:        workspaceStore,
			Auditor:           auditor,
			Health:            httpHealth(searchProvider),
			ReadHeaderTimeout: cfg.HTTP.ReadHeaderTimeout,
			ReadTimeout:       cfg.HTTP.ReadTimeout,
			WriteTimeout:      cfg.HTTP.WriteTimeout,
			IdleTimeout:       cfg.HTTP.IdleTimeout,
			ShutdownTimeout:   cfg.HTTP.ShutdownTimeout,
			MaxHeaderBytes:    cfg.HTTP.MaxHeaderBytes,
			MaxRequestBody:    cfg.HTTP.MaxRequestBody,
			CSP:               cfg.HTTP.CSP,
			ReferrerPolicy:    cfg.HTTP.ReferrerPolicy,
			PermissionsPolicy: cfg.HTTP.PermissionsPolicy,
		}
		// HTTP and STDIO are mutually exclusive transports. When a port is
		// configured the server runs HTTP in the FOREGROUND and returns — it must
		// NOT fall through to RunSTDIO. A container started with `docker run -p
		// ... -e PORT=...` (no `-i`) hands the process a stdin already at EOF;
		// blocking on RunSTDIO there would return instantly and tear down the HTTP
		// server within milliseconds. Running HTTP in the foreground keeps the
		// process alive until ctx is cancelled (SIGINT/SIGTERM).
		logger.Info("HTTP transport starting", "port", cfg.Port, "version", version)
		if err := srv.ServeHTTP(ctx, httpCfg); err != nil {
			logger.Error("HTTP server error", "err", err)
			os.Exit(1)
		}
		logger.Info("shutdown complete")
		return
	}

	// STDIO transport (Port == 0): unchanged from the single-transport path.
	logger.Info("STDIO transport starting", "version", version)
	if err := srv.RunSTDIO(ctx); err != nil {
		if ctx.Err() == nil {
			logger.Error("server error", "err", err)
			os.Exit(1)
		}
	}

	logger.Info("shutdown complete")
}

// osintClientTimeout is the dedicated timeout for keyless OSINT enrichment
// resolvers (crt.sh, Wayback CDX) whose upstreams both have documented
// p50-p99 latency exceeding the 30s shared SSRF client timeout (#592).
const osintClientTimeout = 90 * time.Second

// osintClient builds the shared SSRF-safe client used by every OSINT
// enrichment resolver in company_recon (#592 — ct_logs and archives must get
// identical timeout treatment for their identical latency problem).
func osintClient(allowPrivateIPs bool) *http.Client {
	return scraper.NewSSRFSafeClientWithTimeout(allowPrivateIPs, osintClientTimeout)
}

// edgarUserAgent builds the SEC-required descriptive User-Agent for EDGAR, or
// "" when no contact email is configured (EDGAR provider then stays unregistered
// — SEC blocks requests without a contact UA). Format: "app/version (email)".
func edgarUserAgent(contactEmail string) string {
	if contactEmail == "" {
		return ""
	}
	return "web-researcher-mcp/" + version + " (" + contactEmail + ")"
}

// routerHealth adapts a *search.Router to resources.HealthProvider. The Router
// exposes a strongly-typed Health() search.HealthSnapshot; the resources package
// consumes it through a Health() any interface to avoid importing search. This
// thin wrapper bridges the two without weakening either side's contract.
type routerHealth struct{ r *search.Router }

func (h routerHealth) Health() any { return h.r.Health() }

// localHealth adds the network settings in use to the health snapshot.
type localHealth struct{ router resources.HealthProvider }

func (h localHealth) Health() any {
	body := map[string]any{"status": "healthy", "providers": []any{}}
	if h.router != nil {
		if b, err := json.Marshal(h.router.Health()); err == nil {
			_ = json.Unmarshal(b, &body)
		}
	}
	body["network"] = netenv.Default().Status()
	return body
}

// httpHealth returns a server.HealthSnapshotter for the operator dashboard's
// /dashboard/data endpoint, or nil when no multi-provider Router is configured
// (single provider → no breaker ladder to show; the panel is simply omitted).
func httpHealth(p search.Provider) server.HealthSnapshotter {
	if router, ok := p.(*search.Router); ok {
		return routerHealth{router}
	}
	return nil
}

// completionProviderNames returns the de-duplicated union of every configured
// provider name across all capability families, for the `provider` argument
// completion handler (#193). Built from the same maps the tools use, so it
// reflects exactly what a caller may legitimately pass as `provider`.
func completionProviderNames(deps tools.Dependencies) []string {
	seen := make(map[string]struct{})
	add := func(name string) {
		if name != "" {
			seen[name] = struct{}{}
		}
	}
	for name := range deps.SearchProviders {
		add(name)
	}
	for name := range deps.PatentProviders {
		add(name)
	}
	for name := range deps.AcademicProviders {
		add(name)
	}
	for name := range deps.FilingProviders {
		add(name)
	}
	for name := range deps.CaseProviders {
		add(name)
	}
	for name := range deps.EconProviders {
		add(name)
	}
	for name := range deps.TrialProviders {
		add(name)
	}
	for name := range deps.AwesomeListProviders {
		add(name)
	}
	for name := range deps.LocalProviders {
		add(name)
	}
	for name := range deps.MonarchProviders {
		add(name)
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	return names
}

// grantStdioConsent pre-grants consent, only when no record exists, for the
// per-user features the STDIO operator enabled. consent.GrantIfAbsent never
// resurrects a withdrawn consent. Workspace and session_capture are never
// granted here: workspace is host-owned. session_capture stores the user's
// website logins, so it is granted only when the operator sets
// COOKIE_VAULT_STDIO_CONSENT=true, an explicit opt-in (#241).
func grantStdioConsent(ctx context.Context, cfg *config.Config, mgr consent.Manager, aud audit.Auditor, logger *slog.Logger) {
	grant := func(p consent.Purpose, source string) {
		wrote, err := consent.GrantIfAbsent(ctx, mgr, "default", cfg.StdioUserID, p,
			source, time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			logger.Warn("stdio consent auto-grant failed", "user", cfg.StdioUserID, "purpose", string(p), "err", err)
			return
		}
		if !wrote {
			return
		}
		ev := audit.NewEvent(consent.EventGrant, "default", cfg.StdioUserID)
		ev.Metadata = map[string]any{"purpose": string(p), "granted": true, "source": source}
		aud.Log(ev)
		logger.Info("stdio consent auto-granted", "user", cfg.StdioUserID, "purpose", string(p))
	}
	if cfg.Features.Memory {
		grant(consent.PurposeMemory, "stdio_bootstrap")
	}
	if cfg.Features.UserAnalytics {
		grant(consent.PurposeAnalytics, "stdio_bootstrap")
	}
	if cfg.Features.Monitoring {
		grant(consent.PurposeMonitoring, "stdio_bootstrap")
	}
	if cfg.Features.CookieVault && cfg.CookieVaultStdioConsent {
		grant(consent.PurposeSessionCapture, "stdio_env_optin")
	}
}

// browserStore returns the downloader for machines with no browser, or nil when
// it is turned off or a browser is configured.
func browserStore(cfg *config.Config) *chrome.Store {
	if !cfg.ChromeAutoDownload || cfg.ChromePath != "" {
		return nil
	}
	return chrome.NewStore()
}
