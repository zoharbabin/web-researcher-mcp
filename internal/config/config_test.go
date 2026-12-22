package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "test-api-key")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "test-cx-id")
}

func TestLoadWithRequiredEnvVars(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected no error with required vars set, got: %v", err)
	}
	if cfg.GoogleAPIKey != "test-api-key" {
		t.Errorf("expected GoogleAPIKey=test-api-key, got %s", cfg.GoogleAPIKey)
	}
	if cfg.GoogleCX != "test-cx-id" {
		t.Errorf("expected GoogleCX=test-cx-id, got %s", cfg.GoogleCX)
	}
}

// Google keys are required only when the user explicitly opts into the Google
// provider (SEARCH_PROVIDER=google). These tests pin that contract.
func TestLoadMissingGoogleAPIKey(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "google")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "test-cx-id")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when GOOGLE_CUSTOM_SEARCH_API_KEY is missing under SEARCH_PROVIDER=google")
	}
	if !strings.Contains(err.Error(), "GOOGLE_CUSTOM_SEARCH_API_KEY is required") {
		t.Errorf("expected error about missing API key, got: %v", err)
	}
}

func TestLoadMissingGoogleCX(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "google")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "test-key")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when GOOGLE_CUSTOM_SEARCH_ID is missing under SEARCH_PROVIDER=google")
	}
	if !strings.Contains(err.Error(), "GOOGLE_CUSTOM_SEARCH_ID is required") {
		t.Errorf("expected error about missing CX, got: %v", err)
	}
}

func TestLoadMissingBothRequired(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "google")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when both Google vars are missing under SEARCH_PROVIDER=google")
	}
	if !strings.Contains(err.Error(), "GOOGLE_CUSTOM_SEARCH_API_KEY is required") {
		t.Errorf("expected error about API key, got: %v", err)
	}
	if !strings.Contains(err.Error(), "GOOGLE_CUSTOM_SEARCH_ID is required") {
		t.Errorf("expected error about CX, got: %v", err)
	}
}

// TestLoadMissingExaAPIKey pins that selecting the Exa provider without a key
// fails fast at startup (parity with the brave/serper/tavily required-key gates).
func TestLoadMissingExaAPIKey(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "exa")
	t.Setenv("EXA_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when EXA_API_KEY is missing under SEARCH_PROVIDER=exa")
	}
	if !strings.Contains(err.Error(), "EXA_API_KEY is required") {
		t.Errorf("expected error about EXA_API_KEY, got: %v", err)
	}
}

// TestLoadExaAPIKeyThreaded confirms a present EXA_API_KEY flows into the parsed
// SearchConfig (so the provider, academic-provider, and scrape-tier wiring can
// see it).
func TestLoadExaAPIKeyThreaded(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "exa")
	t.Setenv("EXA_API_KEY", "test-exa-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.ExaAPIKey != "test-exa-key" {
		t.Errorf("EXA_API_KEY should be threaded into Search.ExaAPIKey, got %q", cfg.Search.ExaAPIKey)
	}
}

func TestLoadMissingXQuikAPIKey(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "xquik")
	t.Setenv("XQUIK_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when XQUIK_API_KEY is missing under SEARCH_PROVIDER=xquik")
	}
	if !strings.Contains(err.Error(), "XQUIK_API_KEY is required") {
		t.Errorf("expected error about XQUIK_API_KEY, got: %v", err)
	}
}

func TestLoadXQuikAPIKeyThreaded(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "xquik")
	t.Setenv("XQUIK_API_KEY", "test-xquik-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.XQuikAPIKey != "test-xquik-key" {
		t.Errorf("XQUIK_API_KEY should be threaded into Search.XQuikAPIKey, got %q", cfg.Search.XQuikAPIKey)
	}
}

// TestLoadMissingTavilyAPIKey closes the pre-existing coverage gap for the
// tavily required-key gate (parity with the exa/brave/serper gates).
func TestLoadMissingTavilyAPIKey(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "tavily")
	t.Setenv("TAVILY_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when TAVILY_API_KEY is missing under SEARCH_PROVIDER=tavily")
	}
	if !strings.Contains(err.Error(), "TAVILY_API_KEY is required") {
		t.Errorf("expected error about TAVILY_API_KEY, got: %v", err)
	}
}

func TestLoadMissingTinyFishAPIKey(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "tinyfish")
	t.Setenv("TINYFISH_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when TINYFISH_API_KEY is missing under SEARCH_PROVIDER=tinyfish")
	}
	if !strings.Contains(err.Error(), "TINYFISH_API_KEY is required") {
		t.Errorf("expected error about TINYFISH_API_KEY, got: %v", err)
	}
}

// TestLoadZeroConfigDuckDuckGo pins the documented contract: with no provider
// selected and no Google keys, the server loads cleanly (it falls back to the
// zero-config DuckDuckGo provider at runtime). This is the keyless startup path
// exercised by `docker run -e PORT=...`.
func TestLoadZeroConfigDuckDuckGo(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "")
	t.Setenv("SEARCH_ROUTING", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected keyless zero-config load to succeed, got: %v", err)
	}
	if cfg == nil {
		t.Fatal("expected non-nil config")
	}
}

// TestLoadExplicitDuckDuckGoNoKeys: explicitly selecting DuckDuckGo also needs
// no keys.
func TestLoadExplicitDuckDuckGoNoKeys(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "duckduckgo")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")

	if _, err := Load(); err != nil {
		t.Fatalf("expected SEARCH_PROVIDER=duckduckgo to load without keys, got: %v", err)
	}
}

func TestLoadDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Search.Provider != "google" {
		t.Errorf("expected default provider=google, got %s", cfg.Search.Provider)
	}
	if cfg.Port != 0 {
		t.Errorf("expected default port=0, got %d", cfg.Port)
	}
	if cfg.CacheDir == "" || cfg.CacheDir == "./cache" {
		t.Errorf("expected platform-specific cache dir, got %q", cfg.CacheDir)
	}
	if cfg.CacheMaxMemoryMB != 64 {
		t.Errorf("expected default CacheMaxMemoryMB=64, got %d", cfg.CacheMaxMemoryMB)
	}
	if cfg.RateLimit.PerTenant != 120 {
		t.Errorf("expected default PerTenant=120, got %d", cfg.RateLimit.PerTenant)
	}
	if cfg.RateLimit.Global != 1000 {
		t.Errorf("expected default Global=1000, got %d", cfg.RateLimit.Global)
	}
	if cfg.RateLimit.DailyQuota != 5000 {
		t.Errorf("expected default DailyQuota=5000, got %d", cfg.RateLimit.DailyQuota)
	}
	if cfg.MaxScrapeConcurrency != 5 {
		t.Errorf("expected default MaxScrapeConcurrency=5, got %d", cfg.MaxScrapeConcurrency)
	}
	if cfg.MaxScrapeConcurrencyPerTenant != 5 {
		t.Errorf("expected default MaxScrapeConcurrencyPerTenant to fall back to MaxScrapeConcurrency=5, got %d", cfg.MaxScrapeConcurrencyPerTenant)
	}
	if cfg.LogFormat != "json" {
		t.Errorf("expected default LogFormat=json, got %s", cfg.LogFormat)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("expected default LogLevel=Info, got %v", cfg.LogLevel)
	}
	if !cfg.MetricsEnabled {
		t.Error("expected default MetricsEnabled=true")
	}
	if cfg.AllowPrivateIPs {
		t.Error("expected default AllowPrivateIPs=false")
	}
	if cfg.CacheIsolation != "shared" {
		t.Errorf("expected default CacheIsolation=shared, got %s", cfg.CacheIsolation)
	}
	if cfg.BrowserIdleTimeout != 5*time.Minute {
		t.Errorf("expected default BrowserIdleTimeout=5m, got %s", cfg.BrowserIdleTimeout)
	}
}

// TestLoadBrowserIdleTimeoutExplicitZeroDisables proves #460's env knob:
// BROWSER_IDLE_TIMEOUT=0 must resolve to a real, explicit zero (disabling the
// browser pool's idle-close timer), not silently fall back to the 5-minute
// default the way an unset/empty env var would.
func TestLoadBrowserIdleTimeoutExplicitZeroDisables(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("BROWSER_IDLE_TIMEOUT", "0")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.BrowserIdleTimeout != 0 {
		t.Errorf("expected BrowserIdleTimeout=0 when explicitly disabled, got %s", cfg.BrowserIdleTimeout)
	}
}

// TestLoadBrowserIdleTimeoutCustom proves the env knob threads a custom
// duration through unchanged.
func TestLoadBrowserIdleTimeoutCustom(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("BROWSER_IDLE_TIMEOUT", "90s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.BrowserIdleTimeout != 90*time.Second {
		t.Errorf("expected BrowserIdleTimeout=90s, got %s", cfg.BrowserIdleTimeout)
	}
}

// TestLoadCacheIsolationRequiredWithOAuth proves #484's startup guard: once
// OAUTH_ISSUER_URL is configured (real multi-tenant HTTP mode) and
// CACHE_ISOLATION is left unset, Load must fail rather than silently
// defaulting to "shared" — the footgun this issue exists to close.
func TestLoadCacheIsolationRequiredWithOAuth(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "https://auth.example.com")
	t.Setenv("CACHE_ISOLATION", "")

	if _, err := Load(); err == nil {
		t.Fatal("expected error when OAUTH_ISSUER_URL is set and CACHE_ISOLATION is unset, got nil")
	} else if !strings.Contains(err.Error(), "CACHE_ISOLATION") {
		t.Errorf("expected error to mention CACHE_ISOLATION, got: %v", err)
	}
}

// TestLoadCacheIsolationExplicitSharedAllowedWithOAuth proves the guard
// accepts an explicit "shared" — the point is deliberateness, not forcing
// "tenant" on every OAuth deployment.
func TestLoadCacheIsolationExplicitSharedAllowedWithOAuth(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "https://auth.example.com")
	t.Setenv("OAUTH_AUDIENCE", "https://mcp.example.com/mcp")
	t.Setenv("CACHE_ISOLATION", "shared")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with explicit CACHE_ISOLATION=shared: %v", err)
	}
	if cfg.CacheIsolation != "shared" {
		t.Errorf("expected CacheIsolation=shared, got %s", cfg.CacheIsolation)
	}
}

// TestLoadCacheIsolationDefaultsWithoutOAuth proves the zero-config/STDIO
// path is unaffected: no PORT or no OAUTH_ISSUER_URL means the historical
// default ("shared") still applies without requiring an explicit value.
func TestLoadCacheIsolationDefaultsWithoutOAuth(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "")
	t.Setenv("CACHE_ISOLATION", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error without OAUTH_ISSUER_URL: %v", err)
	}
	if cfg.CacheIsolation != "shared" {
		t.Errorf("expected default CacheIsolation=shared, got %s", cfg.CacheIsolation)
	}
}

// TestCircuitConfigDefaults proves the CircuitConfig defaults (5 failures /
// 60s) apply when CIRCUIT_FAILURE_THRESHOLD / CIRCUIT_RESET_TIMEOUT_SECONDS
// are unset (#468).
func TestCircuitConfigDefaults(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CIRCUIT_FAILURE_THRESHOLD", "")
	t.Setenv("CIRCUIT_RESET_TIMEOUT_SECONDS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Circuit.FailureThreshold != 5 {
		t.Errorf("expected default FailureThreshold=5, got %d", cfg.Circuit.FailureThreshold)
	}
	if cfg.Circuit.ResetTimeoutSecs != 60 {
		t.Errorf("expected default ResetTimeoutSecs=60, got %d", cfg.Circuit.ResetTimeoutSecs)
	}
}

// TestCircuitConfigFromEnv proves CIRCUIT_FAILURE_THRESHOLD /
// CIRCUIT_RESET_TIMEOUT_SECONDS override the defaults (#468).
func TestCircuitConfigFromEnv(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CIRCUIT_FAILURE_THRESHOLD", "8")
	t.Setenv("CIRCUIT_RESET_TIMEOUT_SECONDS", "45")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Circuit.FailureThreshold != 8 {
		t.Errorf("expected FailureThreshold=8, got %d", cfg.Circuit.FailureThreshold)
	}
	if cfg.Circuit.ResetTimeoutSecs != 45 {
		t.Errorf("expected ResetTimeoutSecs=45, got %d", cfg.Circuit.ResetTimeoutSecs)
	}
}

func setCustomEnv(t *testing.T) {
	t.Helper()
	setRequiredEnv(t)
	envVars := map[string]string{
		"SEARCH_PROVIDER":        "brave",
		"BRAVE_API_KEY":          "brave-key-123",
		"PORT":                   "8080",
		"CACHE_DIR":              "/tmp/cache",
		"CACHE_MAX_MEMORY_MB":    "128",
		"RATE_LIMIT_PER_TENANT":  "60",
		"RATE_LIMIT_GLOBAL":      "2000",
		"DAILY_QUOTA_PER_TENANT": "5000",
		"MAX_SCRAPE_CONCURRENCY": "10",
		"LOG_LEVEL":              "debug",
		"LOG_FORMAT":             "text",
		"METRICS_ENABLED":        "false",
		"ALLOW_PRIVATE_IPS":      "true",
		"ALLOWED_ORIGINS":        "http://localhost:3000, https://example.com",
		"ALLOWED_DOMAINS":        "example.com,test.org",
		"REDIS_URL":              "redis://localhost:6379",
		"CHROME_PATH":            "/usr/bin/chromium",
		"OAUTH_ISSUER_URL":       "https://auth.example.com",
		"OAUTH_AUDIENCE":         "my-audience",
		"CACHE_ISOLATION":        "tenant",
	}
	for k, v := range envVars {
		t.Setenv(k, v)
	}
}

func TestLoadCustomSearchProvider(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.Provider != "brave" {
		t.Errorf("expected provider=brave, got %s", cfg.Search.Provider)
	}
	if cfg.Search.BraveAPIKey != "brave-key-123" {
		t.Errorf("expected BraveAPIKey=brave-key-123, got %s", cfg.Search.BraveAPIKey)
	}
}

func TestLoadCustomServerConfig(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 8080 {
		t.Errorf("expected port=8080, got %d", cfg.Port)
	}
}

func TestLoadCustomCacheConfig(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.CacheDir != "/tmp/cache" {
		t.Errorf("expected CacheDir=/tmp/cache, got %s", cfg.CacheDir)
	}
	if cfg.CacheMaxMemoryMB != 128 {
		t.Errorf("expected CacheMaxMemoryMB=128, got %d", cfg.CacheMaxMemoryMB)
	}
	if cfg.RedisURL != "redis://localhost:6379" {
		t.Errorf("expected RedisURL=redis://localhost:6379, got %s", cfg.RedisURL)
	}
}

func TestLoadCustomRateLimits(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.RateLimit.PerTenant != 60 {
		t.Errorf("expected PerTenant=60, got %d", cfg.RateLimit.PerTenant)
	}
	if cfg.RateLimit.Global != 2000 {
		t.Errorf("expected Global=2000, got %d", cfg.RateLimit.Global)
	}
	if cfg.RateLimit.DailyQuota != 5000 {
		t.Errorf("expected DailyQuota=5000, got %d", cfg.RateLimit.DailyQuota)
	}
}

func TestLoadCustomScrapingConfig(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MaxScrapeConcurrency != 10 {
		t.Errorf("expected MaxScrapeConcurrency=10, got %d", cfg.MaxScrapeConcurrency)
	}
	if cfg.MaxScrapeConcurrencyPerTenant != 10 {
		t.Errorf("expected MaxScrapeConcurrencyPerTenant to fall back to the custom MaxScrapeConcurrency=10 when unset, got %d", cfg.MaxScrapeConcurrencyPerTenant)
	}
	if cfg.ChromePath != "/usr/bin/chromium" {
		t.Errorf("expected ChromePath=/usr/bin/chromium, got %s", cfg.ChromePath)
	}
	if !cfg.AllowPrivateIPs {
		t.Error("expected AllowPrivateIPs=true")
	}
}

// TestLoadMaxScrapeConcurrencyPerTenantExplicit proves #463's config knob is
// independently settable, not just a passthrough of MAX_SCRAPE_CONCURRENCY —
// an operator running a shared multi-tenant deployment sets this BELOW the
// global cap to stop one tenant from saturating every slot.
func TestLoadMaxScrapeConcurrencyPerTenantExplicit(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("MAX_SCRAPE_CONCURRENCY", "20")
	t.Setenv("MAX_SCRAPE_CONCURRENCY_PER_TENANT", "2")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MaxScrapeConcurrency != 20 {
		t.Errorf("expected MaxScrapeConcurrency=20, got %d", cfg.MaxScrapeConcurrency)
	}
	if cfg.MaxScrapeConcurrencyPerTenant != 2 {
		t.Errorf("expected explicit MaxScrapeConcurrencyPerTenant=2, got %d", cfg.MaxScrapeConcurrencyPerTenant)
	}
}

func TestLoadCustomObservability(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Errorf("expected LogLevel=Debug, got %v", cfg.LogLevel)
	}
	if cfg.LogFormat != "text" {
		t.Errorf("expected LogFormat=text, got %s", cfg.LogFormat)
	}
	if cfg.MetricsEnabled {
		t.Error("expected MetricsEnabled=false")
	}
}

func TestLoadCustomNetworkConfig(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.AllowedOrigins) != 2 || cfg.AllowedOrigins[0] != "http://localhost:3000" || cfg.AllowedOrigins[1] != "https://example.com" {
		t.Errorf("unexpected AllowedOrigins: %v", cfg.AllowedOrigins)
	}
	if len(cfg.AllowedDomains) != 2 || cfg.AllowedDomains[0] != "example.com" || cfg.AllowedDomains[1] != "test.org" {
		t.Errorf("unexpected AllowedDomains: %v", cfg.AllowedDomains)
	}
}

func TestLoadCustomOAuth(t *testing.T) {
	setCustomEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.OAuth.IssuerURL != "https://auth.example.com" {
		t.Errorf("expected OAuth.IssuerURL=https://auth.example.com, got %s", cfg.OAuth.IssuerURL)
	}
	if cfg.OAuth.Audience != "my-audience" {
		t.Errorf("expected OAuth.Audience=my-audience, got %s", cfg.OAuth.Audience)
	}
}

func TestLoadBraveProviderMissingKey(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "brave")
	t.Setenv("BRAVE_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when SEARCH_PROVIDER=brave without BRAVE_API_KEY")
	}
	if !strings.Contains(err.Error(), "BRAVE_API_KEY is required") {
		t.Errorf("expected error about missing BRAVE_API_KEY, got: %v", err)
	}
}

func TestLoadSerperProviderMissingKey(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "serper")
	t.Setenv("SERPER_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when SEARCH_PROVIDER=serper without SERPER_API_KEY")
	}
	if !strings.Contains(err.Error(), "SERPER_API_KEY is required") {
		t.Errorf("expected error about missing SERPER_API_KEY, got: %v", err)
	}
}

func TestLoadSearXNGProviderMissingURL(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when SEARCH_PROVIDER=searxng without SEARXNG_URL")
	}
	if !strings.Contains(err.Error(), "SEARXNG_URL is required") {
		t.Errorf("expected error about missing SEARXNG_URL, got: %v", err)
	}
}

func TestLoadSearchAPIProviderMissingKey(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searchapi")
	t.Setenv("SEARCHAPI_API_KEY", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when SEARCH_PROVIDER=searchapi without SEARCHAPI_API_KEY")
	}
	if !strings.Contains(err.Error(), "SEARCHAPI_API_KEY is required") {
		t.Errorf("expected error about missing SEARCHAPI_API_KEY, got: %v", err)
	}
}

func TestLoadSearchAPIProviderWithKey(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searchapi")
	t.Setenv("SEARCHAPI_API_KEY", "test-searchapi-key")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.Provider != "searchapi" {
		t.Errorf("expected provider=searchapi, got %s", cfg.Search.Provider)
	}
	if cfg.Search.SearchAPIKey != "test-searchapi-key" {
		t.Errorf("expected SearchAPIKey=test-searchapi-key, got %s", cfg.Search.SearchAPIKey)
	}
}

func TestLoadSearchRouting(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_ROUTING", "brave,google,serper")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.Routing != "brave,google,serper" {
		t.Errorf("expected Routing='brave,google,serper', got %q", cfg.Search.Routing)
	}
}

func TestLoadSearchRoutingRelaxesGoogleRequirement(t *testing.T) {
	// When SEARCH_ROUTING is set, Google keys are not required
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")
	t.Setenv("SEARCH_PROVIDER", "brave")
	t.Setenv("BRAVE_API_KEY", "brave-key")
	t.Setenv("SEARCH_ROUTING", "brave")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("expected no error with routing configured and no Google keys, got: %v", err)
	}
	if cfg.Search.Routing != "brave" {
		t.Errorf("expected Routing='brave', got %q", cfg.Search.Routing)
	}
}

func TestLoadCacheEncryptionKeyValidation(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CACHE_ENCRYPTION_KEY", "tooshort")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid CACHE_ENCRYPTION_KEY length")
	}
	if !strings.Contains(err.Error(), "CACHE_ENCRYPTION_KEY must be exactly 64 hex characters") {
		t.Errorf("expected error about key length, got: %v", err)
	}
}

func TestLoadCacheEncryptionKeyNonHex64(t *testing.T) {
	setRequiredEnv(t)
	// 64 chars but not valid hex — would pass the old len()==64 check and
	// silently fall through to plaintext storage at AES-GCM construction time.
	t.Setenv("CACHE_ENCRYPTION_KEY", strings.Repeat("g", 64))

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for 64-char non-hex CACHE_ENCRYPTION_KEY")
	}
	if !strings.Contains(err.Error(), "CACHE_ENCRYPTION_KEY must be exactly 64 hex characters") {
		t.Errorf("expected error about hex validation, got: %v", err)
	}
}

func TestLoadCacheEncryptionKeyValid(t *testing.T) {
	setRequiredEnv(t)
	validKey := strings.Repeat("ab", 32) // 64 hex chars
	t.Setenv("CACHE_ENCRYPTION_KEY", validKey)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with valid encryption key: %v", err)
	}
	if cfg.CacheEncryptionKey != validKey {
		t.Errorf("expected encryption key to be set")
	}
}

func TestLogLevelParsing(t *testing.T) {
	tests := []struct {
		env      string
		expected slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"DEBUG", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"INFO", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"ERROR", slog.LevelError},
		{"unknown", slog.LevelInfo},
		{"", slog.LevelInfo},
	}

	for _, tt := range tests {
		t.Run("LOG_LEVEL="+tt.env, func(t *testing.T) {
			setRequiredEnv(t)
			if tt.env != "" {
				t.Setenv("LOG_LEVEL", tt.env)
			}

			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.LogLevel != tt.expected {
				t.Errorf("for LOG_LEVEL=%q expected %v, got %v", tt.env, tt.expected, cfg.LogLevel)
			}
		})
	}
}

func TestEnvIntFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "not-a-number")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != 0 {
		t.Errorf("expected port=0 (fallback) for invalid int, got %d", cfg.Port)
	}
}

func TestSplitCSVEmpty(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ALLOWED_ORIGINS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AllowedOrigins != nil {
		t.Errorf("expected nil for empty CSV, got %v", cfg.AllowedOrigins)
	}
}

func TestSplitCSVTrimsSpaces(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ALLOWED_ORIGINS", "  http://a.com  ,  http://b.com  , , ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.AllowedOrigins) != 2 {
		t.Fatalf("expected 2 origins, got %d: %v", len(cfg.AllowedOrigins), cfg.AllowedOrigins)
	}
	if cfg.AllowedOrigins[0] != "http://a.com" {
		t.Errorf("expected first origin=http://a.com, got %s", cfg.AllowedOrigins[0])
	}
	if cfg.AllowedOrigins[1] != "http://b.com" {
		t.Errorf("expected second origin=http://b.com, got %s", cfg.AllowedOrigins[1])
	}
}

func TestLoadHTTPHardeningDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTP.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("expected default ReadHeaderTimeout=5s, got %v", cfg.HTTP.ReadHeaderTimeout)
	}
	if cfg.HTTP.ReadTimeout != 30*time.Second {
		t.Errorf("expected default ReadTimeout=30s, got %v", cfg.HTTP.ReadTimeout)
	}
	if cfg.HTTP.WriteTimeout != 0 {
		t.Errorf("expected default WriteTimeout=0 (unlimited), got %v", cfg.HTTP.WriteTimeout)
	}
	if cfg.HTTP.IdleTimeout != 120*time.Second {
		t.Errorf("expected default IdleTimeout=120s, got %v", cfg.HTTP.IdleTimeout)
	}
	if cfg.HTTP.MaxHeaderBytes != 1<<20 {
		t.Errorf("expected default MaxHeaderBytes=1MB, got %d", cfg.HTTP.MaxHeaderBytes)
	}
	if cfg.HTTP.MaxRequestBody != 10<<20 {
		t.Errorf("expected default MaxRequestBody=10MB, got %d", cfg.HTTP.MaxRequestBody)
	}
	if cfg.HTTP.CSP != "default-src 'none'; frame-ancestors 'none'" {
		t.Errorf("unexpected default CSP: %q", cfg.HTTP.CSP)
	}
	if cfg.HTTP.ReferrerPolicy != "no-referrer" {
		t.Errorf("unexpected default ReferrerPolicy: %q", cfg.HTTP.ReferrerPolicy)
	}
	if cfg.HTTP.PermissionsPolicy != "geolocation=(), camera=(), microphone=()" {
		t.Errorf("unexpected default PermissionsPolicy: %q", cfg.HTTP.PermissionsPolicy)
	}
	if !cfg.CORSStrict {
		t.Error("expected default CORSStrict=true (fail-closed)")
	}
}

// TestLoadCORSStrictOptOut verifies the documented escape hatch: setting
// CORS_STRICT=false restores the legacy permissive reflect-any-Origin behavior.
func TestLoadCORSStrictOptOut(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CORS_STRICT", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.CORSStrict {
		t.Error("expected CORSStrict=false when CORS_STRICT=false is set explicitly")
	}
}

func TestLoadHTTPHardeningCustom(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("HTTP_READ_HEADER_TIMEOUT", "2s")
	t.Setenv("HTTP_READ_TIMEOUT", "10s")
	t.Setenv("HTTP_WRITE_TIMEOUT", "90s")
	t.Setenv("HTTP_IDLE_TIMEOUT", "60s")
	t.Setenv("HTTP_MAX_HEADER_BYTES", "2048")
	t.Setenv("MAX_REQUEST_BODY_BYTES", "4096")
	t.Setenv("HTTP_CSP", "default-src 'self'")
	t.Setenv("HTTP_REFERRER_POLICY", "same-origin")
	t.Setenv("HTTP_PERMISSIONS_POLICY", "camera=()")
	t.Setenv("CORS_STRICT", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTP.ReadHeaderTimeout != 2*time.Second {
		t.Errorf("expected ReadHeaderTimeout=2s, got %v", cfg.HTTP.ReadHeaderTimeout)
	}
	if cfg.HTTP.ReadTimeout != 10*time.Second {
		t.Errorf("expected ReadTimeout=10s, got %v", cfg.HTTP.ReadTimeout)
	}
	if cfg.HTTP.WriteTimeout != 90*time.Second {
		t.Errorf("expected WriteTimeout=90s, got %v", cfg.HTTP.WriteTimeout)
	}
	if cfg.HTTP.IdleTimeout != 60*time.Second {
		t.Errorf("expected IdleTimeout=60s, got %v", cfg.HTTP.IdleTimeout)
	}
	if cfg.HTTP.MaxHeaderBytes != 2048 {
		t.Errorf("expected MaxHeaderBytes=2048, got %d", cfg.HTTP.MaxHeaderBytes)
	}
	if cfg.HTTP.MaxRequestBody != 4096 {
		t.Errorf("expected MaxRequestBody=4096, got %d", cfg.HTTP.MaxRequestBody)
	}
	if cfg.HTTP.CSP != "default-src 'self'" {
		t.Errorf("expected CSP set, got %q", cfg.HTTP.CSP)
	}
	if cfg.HTTP.ReferrerPolicy != "same-origin" {
		t.Errorf("expected ReferrerPolicy=same-origin, got %q", cfg.HTTP.ReferrerPolicy)
	}
	if cfg.HTTP.PermissionsPolicy != "camera=()" {
		t.Errorf("expected PermissionsPolicy=camera=(), got %q", cfg.HTTP.PermissionsPolicy)
	}
	if !cfg.CORSStrict {
		t.Error("expected CORSStrict=true")
	}
}

func TestLoadHTTPHardeningInvalidFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("HTTP_READ_HEADER_TIMEOUT", "not-a-duration")
	t.Setenv("HTTP_MAX_HEADER_BYTES", "not-an-int")
	t.Setenv("CORS_STRICT", "not-a-bool")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTP.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("expected fallback ReadHeaderTimeout=5s for invalid duration, got %v", cfg.HTTP.ReadHeaderTimeout)
	}
	if cfg.HTTP.MaxHeaderBytes != 1<<20 {
		t.Errorf("expected fallback MaxHeaderBytes=1MB for invalid int, got %d", cfg.HTTP.MaxHeaderBytes)
	}
	if !cfg.CORSStrict {
		t.Error("expected fallback CORSStrict=true for invalid bool")
	}
}

func TestLoadScopeDefaults(t *testing.T) {
	setRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.OAuth.EnforceScopes {
		t.Error("expected default EnforceScopes=false")
	}
	if cfg.OAuth.RequiredScopes != nil {
		t.Errorf("expected default RequiredScopes=nil, got %v", cfg.OAuth.RequiredScopes)
	}
}

func TestLoadScopeCustom(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ENFORCE_SCOPES", "true")
	t.Setenv("REQUIRED_SCOPES", "research, tool:web_search")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.OAuth.EnforceScopes {
		t.Error("expected EnforceScopes=true")
	}
	if len(cfg.OAuth.RequiredScopes) != 2 || cfg.OAuth.RequiredScopes[0] != "research" || cfg.OAuth.RequiredScopes[1] != "tool:web_search" {
		t.Errorf("unexpected RequiredScopes: %v", cfg.OAuth.RequiredScopes)
	}
}

func TestLoadEnforceScopesInvalidFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ENFORCE_SCOPES", "not-a-bool")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.OAuth.EnforceScopes {
		t.Error("expected fallback EnforceScopes=false for invalid bool")
	}
}

func TestLoadRateLimitNewDefaults(t *testing.T) {
	setRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.RateLimit.PerIP != 0 {
		t.Errorf("expected default PerIP=0, got %d", cfg.RateLimit.PerIP)
	}
	if cfg.RateLimit.TrustProxy {
		t.Error("expected default TrustProxy=false")
	}
	if cfg.RateLimit.Persist {
		t.Error("expected default Persist=false")
	}
}

func TestLoadRateLimitNewCustom(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("RATE_LIMIT_PER_IP", "300")
	t.Setenv("TRUST_PROXY", "true")
	t.Setenv("RATE_LIMIT_PERSIST", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.RateLimit.PerIP != 300 {
		t.Errorf("expected PerIP=300, got %d", cfg.RateLimit.PerIP)
	}
	if !cfg.RateLimit.TrustProxy {
		t.Error("expected TrustProxy=true")
	}
	if !cfg.RateLimit.Persist {
		t.Error("expected Persist=true")
	}
}

func TestLoadRateLimitPerIPInvalidFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("RATE_LIMIT_PER_IP", "not-an-int")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.RateLimit.PerIP != 0 {
		t.Errorf("expected fallback PerIP=0, got %d", cfg.RateLimit.PerIP)
	}
}

func TestLoadAuditNewDefaults(t *testing.T) {
	setRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.MaxBytes != 100<<20 {
		t.Errorf("expected default Audit.MaxBytes=100MB, got %d", cfg.Audit.MaxBytes)
	}
	if cfg.Audit.RetentionDays != 180 {
		t.Errorf("expected default Audit.RetentionDays=180, got %d", cfg.Audit.RetentionDays)
	}
}

func TestLoadAuditMaxBytesCustom(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUDIT_MAX_BYTES", "5242880")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.MaxBytes != 5242880 {
		t.Errorf("expected Audit.MaxBytes=5242880, got %d", cfg.Audit.MaxBytes)
	}
}

func TestLoadAuditMaxBytesInvalidFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUDIT_MAX_BYTES", "not-an-int")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.MaxBytes != 100<<20 {
		t.Errorf("expected fallback Audit.MaxBytes=100MB, got %d", cfg.Audit.MaxBytes)
	}
}

func TestLoadAuditRetentionClamp(t *testing.T) {
	tests := []struct {
		env      string
		expected int
	}{
		{"0", 0},        // disabled, not clamped
		{"1", 180},      // below floor clamps up
		{"179", 180},    // just below floor
		{"180", 180},    // at floor
		{"365", 365},    // within range, unchanged
		{"3650", 3650},  // at ceiling
		{"99999", 3650}, // above ceiling clamps down
	}
	for _, tt := range tests {
		t.Run("AUDIT_RETENTION_DAYS="+tt.env, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("AUDIT_RETENTION_DAYS", tt.env)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Audit.RetentionDays != tt.expected {
				t.Errorf("for AUDIT_RETENTION_DAYS=%s expected %d, got %d", tt.env, tt.expected, cfg.Audit.RetentionDays)
			}
		})
	}
}

func TestLoadAuditRetentionInvalidFallback(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUDIT_RETENTION_DAYS", "not-an-int")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// envInt falls back to 180 (the default), which is the clamp floor.
	if cfg.Audit.RetentionDays != 180 {
		t.Errorf("expected fallback Audit.RetentionDays=180, got %d", cfg.Audit.RetentionDays)
	}
}

func TestLoadAuditWebhookURLValid(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUDIT_WEBHOOK_URL", "https://siem.example.com/ingest")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.WebhookURL != "https://siem.example.com/ingest" {
		t.Errorf("expected Audit.WebhookURL to be set, got %q", cfg.Audit.WebhookURL)
	}
}

func TestLoadAuditWebhookURLEmptyByDefault(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Audit.WebhookURL != "" {
		t.Errorf("expected Audit.WebhookURL to default to empty, got %q", cfg.Audit.WebhookURL)
	}
}

func TestLoadAuditWebhookURLInvalid(t *testing.T) {
	tests := []string{
		"not-a-url",
		"ftp://siem.example.com/ingest", // wrong scheme
		"https://",                      // no host
		"http:///path",                  // no host
	}
	for _, v := range tests {
		t.Run(v, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("AUDIT_WEBHOOK_URL", v)

			_, err := Load()
			if err == nil {
				t.Fatalf("expected error for AUDIT_WEBHOOK_URL=%q", v)
			}
			if !strings.Contains(err.Error(), "AUDIT_WEBHOOK_URL must be a valid absolute http(s) URL") {
				t.Errorf("expected error about AUDIT_WEBHOOK_URL, got: %v", err)
			}
		})
	}
}

func TestLoadAdminAPIKeyTooShort(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ADMIN_API_KEY", strings.Repeat("a", 15)) // 15 chars

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for ADMIN_API_KEY shorter than 16 chars")
	}
	if !strings.Contains(err.Error(), "ADMIN_API_KEY must be at least 16 characters") {
		t.Errorf("expected error about admin key length, got: %v", err)
	}
}

func TestLoadAdminAPIKeyAccepted(t *testing.T) {
	setRequiredEnv(t)
	key := strings.Repeat("a", 16) // 16 chars
	t.Setenv("ADMIN_API_KEY", key)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with 16-char admin key: %v", err)
	}
	if cfg.AdminAPIKey != key {
		t.Errorf("expected AdminAPIKey to be set")
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("expected no warnings when only ADMIN_API_KEY is set, got: %v", cfg.Warnings)
	}
}

func TestLoadAdminAPIKeyEmptyAllowed(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ADMIN_API_KEY", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with empty admin key: %v", err)
	}
	if cfg.AdminAPIKey != "" {
		t.Errorf("expected empty AdminAPIKey")
	}
}

// TestLoadLegacyCacheAdminKeyAccepted verifies backward compatibility: the
// deprecated CACHE_ADMIN_KEY still works and produces a deprecation warning.
func TestLoadLegacyCacheAdminKeyAccepted(t *testing.T) {
	setRequiredEnv(t)
	key := strings.Repeat("b", 20)
	t.Setenv("CACHE_ADMIN_KEY", key)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with legacy admin key: %v", err)
	}
	if cfg.AdminAPIKey != key {
		t.Errorf("expected legacy CACHE_ADMIN_KEY to populate AdminAPIKey")
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected a deprecation warning for CACHE_ADMIN_KEY")
	}
}

// TestLoadAdminKeyPrecedence verifies ADMIN_API_KEY wins when both are set and
// a warning is emitted to remove the deprecated name.
func TestLoadAdminKeyPrecedence(t *testing.T) {
	setRequiredEnv(t)
	newKey := strings.Repeat("c", 18)
	t.Setenv("ADMIN_API_KEY", newKey)
	t.Setenv("CACHE_ADMIN_KEY", strings.Repeat("d", 18))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AdminAPIKey != newKey {
		t.Errorf("expected ADMIN_API_KEY to take precedence over CACHE_ADMIN_KEY")
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected a warning when both admin key vars are set")
	}
}

// TestLoadLegacyCacheAdminKeyTooShort verifies the length error message names
// the legacy variable when only the legacy variable is set.
func TestLoadLegacyCacheAdminKeyTooShort(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CACHE_ADMIN_KEY", strings.Repeat("a", 15))

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for CACHE_ADMIN_KEY shorter than 16 chars")
	}
	if !strings.Contains(err.Error(), "CACHE_ADMIN_KEY must be at least 16 characters") {
		t.Errorf("expected error to name the legacy var, got: %v", err)
	}
}

// TestLoadAdminAPIKeyPrevValidation is the #488 config-validation guard:
// ADMIN_API_KEY_PREV follows the same minimum-length rule as ADMIN_API_KEY.
func TestLoadAdminAPIKeyPrevValidation(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ADMIN_API_KEY", strings.Repeat("a", 16))
	t.Setenv("ADMIN_API_KEY_PREV", strings.Repeat("b", 15)) // 15 chars, too short

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for ADMIN_API_KEY_PREV shorter than 16 chars")
	}
	if !strings.Contains(err.Error(), "ADMIN_API_KEY_PREV must be at least 16 characters") {
		t.Errorf("expected error about prev-key length, got: %v", err)
	}
}

// TestLoadAdminAPIKeyPrevAccepted verifies the dual-key grace-period pattern:
// both the current and previous admin key are accepted into config, with no
// warning when ADMIN_API_KEY is also set.
func TestLoadAdminAPIKeyPrevAccepted(t *testing.T) {
	setRequiredEnv(t)
	current := strings.Repeat("a", 16)
	prev := strings.Repeat("b", 16)
	t.Setenv("ADMIN_API_KEY", current)
	t.Setenv("ADMIN_API_KEY_PREV", prev)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with valid dual admin keys: %v", err)
	}
	if cfg.AdminAPIKey != current {
		t.Errorf("expected AdminAPIKey to be set to the current key")
	}
	if cfg.AdminAPIKeyPrev != prev {
		t.Errorf("expected AdminAPIKeyPrev to be set to the previous key")
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("expected no warnings when both admin keys are set validly, got: %v", cfg.Warnings)
	}
}

// TestLoadAdminAPIKeyPrevWithoutCurrentWarns verifies that setting only the
// previous key (no current key, so admin endpoints are disabled entirely) is
// flagged as a no-op rather than silently ignored.
func TestLoadAdminAPIKeyPrevWithoutCurrentWarns(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("ADMIN_API_KEY", "")
	t.Setenv("ADMIN_API_KEY_PREV", strings.Repeat("b", 16))

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected a warning when ADMIN_API_KEY_PREV is set without ADMIN_API_KEY")
	}
}

func TestLoadCacheEncryptionKeyPrevValidation(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("CACHE_ENCRYPTION_KEY_PREV", "not-hex-and-too-short")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid CACHE_ENCRYPTION_KEY_PREV")
	}
	if !strings.Contains(err.Error(), "CACHE_ENCRYPTION_KEY_PREV must be exactly 64 hex characters") {
		t.Errorf("expected error about prev key, got: %v", err)
	}
}

func TestLoadCacheEncryptionKeyPrevNonHex64(t *testing.T) {
	setRequiredEnv(t)
	// Exactly 64 chars but not all hex (contains 'g').
	t.Setenv("CACHE_ENCRYPTION_KEY_PREV", strings.Repeat("g", 64))

	_, err := Load()
	if err == nil {
		t.Fatal("expected error for 64-char non-hex CACHE_ENCRYPTION_KEY_PREV")
	}
	if !strings.Contains(err.Error(), "CACHE_ENCRYPTION_KEY_PREV must be exactly 64 hex characters") {
		t.Errorf("expected error about prev key, got: %v", err)
	}
}

func TestLoadCacheEncryptionKeyPrevValid(t *testing.T) {
	setRequiredEnv(t)
	validKey := strings.Repeat("ab", 32) // 64 hex chars
	t.Setenv("CACHE_ENCRYPTION_KEY_PREV", validKey)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error with valid prev key: %v", err)
	}
	if cfg.CacheEncryptionKeyPrev != validKey {
		t.Errorf("expected CacheEncryptionKeyPrev to be set")
	}
}

func TestLoadDataRegion(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DataRegion != "" {
		t.Errorf("expected default DataRegion empty, got %q", cfg.DataRegion)
	}

	t.Setenv("DATA_REGION", "eu-central-1")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DataRegion != "eu-central-1" {
		t.Errorf("expected DataRegion=eu-central-1, got %q", cfg.DataRegion)
	}
}

func TestIsHex64(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{strings.Repeat("a", 64), true},
		{strings.Repeat("A", 64), true},
		{strings.Repeat("0", 64), true},
		{strings.Repeat("F", 64), true},
		{strings.Repeat("a", 63), false}, // too short
		{strings.Repeat("a", 65), false}, // too long
		{strings.Repeat("g", 64), false}, // non-hex
		{"", false},
	}
	for _, tt := range tests {
		if got := isHex64(tt.in); got != tt.want {
			t.Errorf("isHex64(len=%d) = %v, want %v", len(tt.in), got, tt.want)
		}
	}
}

func TestConfigStillReturnedOnError(t *testing.T) {
	t.Setenv("SEARCH_PROVIDER", "google")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_API_KEY", "")
	t.Setenv("GOOGLE_CUSTOM_SEARCH_ID", "")

	cfg, err := Load()
	if err == nil {
		t.Fatal("expected validation error")
	}
	// Config should still be returned (partial) even with errors
	if cfg == nil {
		t.Fatal("expected non-nil config even on error")
	}
}

func TestInsecureDefaultWarningWhenHTTPWithoutIssuer(t *testing.T) {
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	found := false
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "UNAUTHENTICATED") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected an insecure-default warning when PORT set without OAUTH_ISSUER_URL; warnings=%v", cfg.Warnings)
	}
}

func TestNoInsecureWarningWhenIssuerSet(t *testing.T) {
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "https://issuer.example.com")
	t.Setenv("OAUTH_AUDIENCE", "https://mcp.example.com/mcp")
	t.Setenv("CACHE_ISOLATION", "tenant")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "UNAUTHENTICATED") {
			t.Errorf("did not expect insecure-default warning when issuer is set; got %q", w)
		}
	}
}

func TestNoInsecureWarningInSTDIO(t *testing.T) {
	t.Setenv("PORT", "0")
	t.Setenv("OAUTH_ISSUER_URL", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "UNAUTHENTICATED") {
			t.Errorf("STDIO (PORT=0) must not warn about HTTP exposure; got %q", w)
		}
	}
}

func TestStdioUserID(t *testing.T) {
	t.Run("unset → empty, no warning", func(t *testing.T) {
		t.Setenv("STDIO_USER_ID", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.StdioUserID != "" {
			t.Errorf("expected empty, got %q", cfg.StdioUserID)
		}
		for _, w := range cfg.Warnings {
			if strings.Contains(w, "STDIO_USER_ID") {
				t.Errorf("unexpected STDIO_USER_ID warning when unset: %q", w)
			}
		}
	})

	t.Run("valid email-like id (STDIO) → set", func(t *testing.T) {
		t.Setenv("PORT", "0")
		t.Setenv("STDIO_USER_ID", "alice.smith@corp-1")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.StdioUserID != "alice.smith@corp-1" {
			t.Errorf("expected the id to be set, got %q", cfg.StdioUserID)
		}
	})

	t.Run("invalid values → unset + warning", func(t *testing.T) {
		for _, bad := range []string{"a:b", "a b", "anonymous", "has\tctrl", strings.Repeat("x", 129)} {
			t.Setenv("PORT", "0")
			t.Setenv("STDIO_USER_ID", bad)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%q): %v", bad, err)
			}
			if cfg.StdioUserID != "" {
				t.Errorf("%q should be rejected, got %q", bad, cfg.StdioUserID)
			}
			found := false
			for _, w := range cfg.Warnings {
				if strings.Contains(w, "STDIO_USER_ID is invalid") {
					found = true
				}
			}
			if !found {
				t.Errorf("expected invalid warning for %q", bad)
			}
		}
	})

	t.Run("HTTP mode → ignored + warning", func(t *testing.T) {
		t.Setenv("PORT", "8080")
		t.Setenv("STDIO_USER_ID", "alice")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.StdioUserID != "" {
			t.Errorf("STDIO_USER_ID must be empty in HTTP mode, got %q", cfg.StdioUserID)
		}
		found := false
		for _, w := range cfg.Warnings {
			if strings.Contains(w, "ignored whenever PORT is set") {
				found = true
			}
		}
		if !found {
			t.Error("expected HTTP-mode ignored warning")
		}
	})
}

// =============================================================================
// SearXNG auth (issue #109)
// =============================================================================

func TestSplitSearXNGBasicAuth(t *testing.T) {
	tests := []struct {
		name, in, user, pass string
		ok                   bool
	}{
		{"valid", "alice:secret", "alice", "secret", true},
		{"colon in password", "u:a:b:c", "u", "a:b:c", true},
		{"no colon", "nocolon", "", "", false},
		{"empty user", ":pass", "", "", false},
		{"empty pass", "user:", "", "", false},
		{"empty", "", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, p, ok := splitSearXNGBasicAuth(tt.in)
			if ok != tt.ok || u != tt.user || p != tt.pass {
				t.Errorf("splitSearXNGBasicAuth(%q) = (%q,%q,%v), want (%q,%q,%v)", tt.in, u, p, ok, tt.user, tt.pass, tt.ok)
			}
		})
	}
}

func TestParseSearXNGHeaders(t *testing.T) {
	t.Run("empty => nil, no errors", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("")
		if m != nil || len(errs) != 0 {
			t.Errorf("expected (nil, nil), got (%v, %v)", m, errs)
		}
		m, errs = parseSearXNGHeaders("   ")
		if m != nil || len(errs) != 0 {
			t.Errorf("whitespace-only: expected (nil, nil), got (%v, %v)", m, errs)
		}
	})

	t.Run("valid pairs with trimming", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("  X-Api-Key :  abc , CF-Access-Client-Id: xyz ")
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		// Names are canonicalized: "CF-Access-Client-Id" => "Cf-Access-Client-Id".
		if m["X-Api-Key"] != "abc" || m["Cf-Access-Client-Id"] != "xyz" {
			t.Errorf("unexpected map: %v", m)
		}
	})

	t.Run("value may contain colons", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("Authorization: Bearer abc:def")
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if m["Authorization"] != "Bearer abc:def" {
			t.Errorf("got %q", m["Authorization"])
		}
	})

	t.Run("blank/doubled/trailing commas skipped", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("X-A: 1,,X-B: 2, ")
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if len(m) != 2 || m["X-A"] != "1" || m["X-B"] != "2" {
			t.Errorf("unexpected map: %v", m)
		}
	})

	t.Run("duplicate name last wins", func(t *testing.T) {
		m, _ := parseSearXNGHeaders("X-A: 1, X-A: 2")
		if m["X-A"] != "2" {
			t.Errorf("expected last-wins '2', got %q", m["X-A"])
		}
	})

	t.Run("case-variant names canonicalize and dedup deterministically", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("x-api-key: 1, X-API-KEY: 2")
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if len(m) != 1 || m["X-Api-Key"] != "2" {
			t.Errorf("expected single canonical key X-Api-Key=2, got %v", m)
		}
	})

	t.Run("empty value allowed (RFC 7230)", func(t *testing.T) {
		m, errs := parseSearXNGHeaders("X-Flag:")
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if v, ok := m["X-Flag"]; !ok || v != "" {
			t.Errorf("expected X-Flag set to empty string, got %v (ok=%v)", m, ok)
		}
	})

	t.Run("comma in value splits into a malformed second entry", func(t *testing.T) {
		// Documented limitation: commas delimit pairs, so "a, b" splits and the
		// "b" fragment has no colon => fail-closed error (never silently mangled).
		_, errs := parseSearXNGHeaders("X-List: a, b")
		if len(errs) != 1 || !strings.Contains(errs[0], "missing a ':'") {
			t.Errorf("expected the post-comma fragment to error, got %v", errs)
		}
	})

	t.Run("missing colon => generic error, no value leak", func(t *testing.T) {
		_, errs := parseSearXNGHeaders("BadEntryWithoutColon")
		if len(errs) != 1 || !strings.Contains(errs[0], "missing a ':'") {
			t.Fatalf("expected missing-colon error, got %v", errs)
		}
		if strings.Contains(errs[0], "BadEntryWithoutColon") {
			t.Errorf("error must not echo the raw entry: %q", errs[0])
		}
	})

	t.Run("invalid token name", func(t *testing.T) {
		_, errs := parseSearXNGHeaders("X Bad: v")
		if len(errs) != 1 || !strings.Contains(errs[0], "not a valid HTTP token") {
			t.Errorf("expected token error, got %v", errs)
		}
	})

	t.Run("CRLF/NUL in value rejected without leaking value", func(t *testing.T) {
		for _, bad := range []string{"X-Inject: a\r\nEvil: 1", "X-Inject: a\nb", "X-Inject: a\x00b"} {
			_, errs := parseSearXNGHeaders(bad)
			if len(errs) != 1 || !strings.Contains(errs[0], "forbidden control character") {
				t.Fatalf("expected control-char rejection for %q, got %v", bad, errs)
			}
			if strings.Contains(errs[0], "Evil") || strings.Contains(errs[0], "\n") || strings.Contains(errs[0], "\x00") {
				t.Errorf("error leaked the value: %q", errs[0])
			}
		}
	})
}

func TestLoadSearXNGBasicAuthValid(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "http://localhost:8080")
	t.Setenv("SEARXNG_BASIC_AUTH", "svc:a:b:c") // colon-in-password, valid shape
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.SearXNGBasicAuth != "svc:a:b:c" {
		t.Errorf("basic auth stored verbatim, got %q", cfg.Search.SearXNGBasicAuth)
	}
}

func TestLoadSearXNGBasicAuthMalformedFailsClosedRedacted(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "http://localhost:8080")
	t.Setenv("SEARXNG_BASIC_AUTH", "topsecretpassword") // no colon
	_, err := Load()
	if err == nil {
		t.Fatal("expected fail-closed error for malformed SEARXNG_BASIC_AUTH")
	}
	if strings.Contains(err.Error(), "topsecretpassword") {
		t.Errorf("error leaked the credential: %v", err)
	}
}

func TestLoadSearXNGHeadersValid(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "http://localhost:8080")
	t.Setenv("SEARXNG_HEADERS", "X-Api-Key: abc, CF-Access-Client-Id: xyz")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.SearXNGHeaders["X-Api-Key"] != "abc" || cfg.Search.SearXNGHeaders["Cf-Access-Client-Id"] != "xyz" {
		t.Errorf("unexpected headers map: %v", cfg.Search.SearXNGHeaders)
	}
}

func TestLoadSearXNGHeadersInjectionFailsClosedRedacted(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "http://localhost:8080")
	t.Setenv("SEARXNG_HEADERS", "X-Token: secretval\r\nEvil-Injected: 1")
	_, err := Load()
	if err == nil {
		t.Fatal("expected fail-closed error for CRLF in SEARXNG_HEADERS")
	}
	if strings.Contains(err.Error(), "secretval") || strings.Contains(err.Error(), "Evil-Injected") {
		t.Errorf("error leaked header value/injected name: %v", err)
	}
}

func TestLoadSearXNGAuthUnsetZeroConfig(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SEARCH_PROVIDER", "searxng")
	t.Setenv("SEARXNG_URL", "http://localhost:8080")
	t.Setenv("SEARXNG_BASIC_AUTH", "")
	t.Setenv("SEARXNG_HEADERS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Search.SearXNGBasicAuth != "" || cfg.Search.SearXNGHeaders != nil {
		t.Errorf("expected zero-config (empty/nil), got auth=%q headers=%v", cfg.Search.SearXNGBasicAuth, cfg.Search.SearXNGHeaders)
	}
}

// setDegoogEnv pins every degoog variable so a developer's shell cannot leak in.
func setDegoogEnv(t *testing.T, provider, rawURL, key string) {
	t.Helper()
	t.Setenv("SEARCH_PROVIDER", provider)
	t.Setenv("SEARCH_ROUTING", "")
	t.Setenv("DEGOOG_URL", rawURL)
	t.Setenv("DEGOOG_API_KEY", key)
}

func TestLoadDegoogProviderMissingURL(t *testing.T) {
	setDegoogEnv(t, "degoog", "", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DEGOOG_URL is required when SEARCH_PROVIDER=degoog") {
		t.Fatalf("want missing DEGOOG_URL error, got: %v", err)
	}
}

func TestLoadDegoogURLValidation(t *testing.T) {
	rejected := []string{
		"ftp://h", "localhost:4444", "/relative", "http://", "http://:4444", "http://[]:4444", "http://user:pass@h",
		"http://h/?x=1", "http://h/?", "http://h/#f", "http://h/#", "javascript:alert(1)",
	}
	for _, raw := range rejected {
		t.Run("reject "+raw, func(t *testing.T) {
			setDegoogEnv(t, "degoog", raw, "")
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "DEGOOG_URL must be") {
				t.Fatalf("want DEGOOG_URL validation error for %q, got: %v", raw, err)
			}
			if strings.Contains(err.Error(), "user:pass") || strings.Contains(err.Error(), "x=1") {
				t.Errorf("error echoes the URL: %v", err)
			}
		})
	}
	for _, raw := range []string{"http://localhost:4444", "https://search.example/degoog/"} {
		t.Run("accept "+raw, func(t *testing.T) {
			setDegoogEnv(t, "degoog", raw, "")
			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", raw, err)
			}
			if cfg.Search.DegoogURL != raw {
				t.Errorf("DegoogURL = %q, want %q", cfg.Search.DegoogURL, raw)
			}
		})
	}
}

// DEGOOG_URL can be a SEARCH_ROUTING member, so it is validated even when
// degoog is not the selected provider.
func TestLoadDegoogURLValidatedWhenNotSelected(t *testing.T) {
	setDegoogEnv(t, "duckduckgo", "ftp://h", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DEGOOG_URL must be") {
		t.Fatalf("want DEGOOG_URL validation error, got: %v", err)
	}
}

func TestLoadDegoogAPIKey(t *testing.T) {
	cases := []struct{ name, url, raw, want string }{
		{"unset", "http://localhost:4444", "", ""},
		{"trimmed", "http://localhost:4444", " k \n", "k"},
		{"key without URL is a no-op", "", "k", "k"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider := "degoog"
			if c.url == "" {
				provider = "duckduckgo"
			}
			setDegoogEnv(t, provider, c.url, c.raw)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Search.DegoogAPIKey != c.want {
				t.Errorf("DegoogAPIKey = %q, want %q", cfg.Search.DegoogAPIKey, c.want)
			}
		})
	}
}

// The MCP authorization spec requires audience validation. An issuer without an
// audience can never validate anything, so startup must fail with a clear error.
func TestLoadOAuthAudienceRequiredWithIssuer(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "https://auth.example.com")
	t.Setenv("OAUTH_AUDIENCE", "")
	t.Setenv("CACHE_ISOLATION", "tenant")

	_, err := Load()
	if err == nil {
		t.Fatal("expected an error when OAUTH_ISSUER_URL is set without OAUTH_AUDIENCE")
	}
	if !strings.Contains(err.Error(), "OAUTH_AUDIENCE") {
		t.Errorf("error should name OAUTH_AUDIENCE, got: %v", err)
	}
}

func TestLoadOAuthAudienceNotRequiredWithoutIssuerOrPort(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("OAUTH_AUDIENCE", "")

	// No issuer (unauthenticated HTTP): fine.
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "")
	if _, err := Load(); err != nil {
		t.Errorf("no issuer, HTTP mode: unexpected error %v", err)
	}
	// No PORT (STDIO): the OAuth settings are not used.
	t.Setenv("PORT", "")
	t.Setenv("OAUTH_ISSUER_URL", "https://auth.example.com")
	if _, err := Load(); err != nil {
		t.Errorf("STDIO mode: unexpected error %v", err)
	}
}

func TestLoadOAuthResourceURL(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PORT", "8080")
	t.Setenv("OAUTH_ISSUER_URL", "https://auth.example.com")
	t.Setenv("OAUTH_AUDIENCE", "https://mcp.example.com/mcp")
	t.Setenv("OAUTH_RESOURCE_URL", "https://public.example.com/mcp")
	t.Setenv("CACHE_ISOLATION", "tenant")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OAuth.ResourceURL != "https://public.example.com/mcp" {
		t.Errorf("ResourceURL = %q", cfg.OAuth.ResourceURL)
	}
}

func TestCanonicalPublicURL(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"nothing set", Config{}, ""},
		{"PUBLIC_URL wins", Config{PublicURL: "https://a.example/mcp", OAuth: OAuthConfig{ResourceURL: "https://b.example/mcp", Audience: "https://c.example/mcp"}}, "https://a.example/mcp"},
		{"then the OAuth resource URL", Config{OAuth: OAuthConfig{ResourceURL: "https://b.example/mcp", Audience: "https://c.example/mcp"}}, "https://b.example/mcp"},
		{"then the audience", Config{OAuth: OAuthConfig{Audience: "https://c.example/mcp"}}, "https://c.example/mcp"},
		{"skips a value that is not an http(s) URL", Config{PublicURL: "mcp-server", OAuth: OAuthConfig{Audience: "https://c.example/mcp"}}, "https://c.example/mcp"},
		{"no usable value at all", Config{PublicURL: "ftp://x.example", OAuth: OAuthConfig{Audience: "mcp-server"}}, ""},
	}
	for _, tc := range cases {
		if got := tc.cfg.CanonicalPublicURL(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLoadPublicURL(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("PUBLIC_URL", "https://mcp.example.com/mcp")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.PublicURL != "https://mcp.example.com/mcp" || cfg.CanonicalPublicURL() != cfg.PublicURL {
		t.Errorf("PublicURL = %q", cfg.PublicURL)
	}
}

func TestLoadMRTRSettings(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("RESEARCH_PANEL_CONFIRM_ABOVE_COST_USD", "0.25")
	t.Setenv("MRTR_STATE_KEY", "secret-state-key")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ResearchPanel.ConfirmAboveCostUSD != 0.25 {
		t.Errorf("ConfirmAboveCostUSD = %v, want 0.25", cfg.ResearchPanel.ConfirmAboveCostUSD)
	}
	if cfg.MRTRStateKey != "secret-state-key" {
		t.Errorf("MRTRStateKey not loaded")
	}
}

func TestLoadMRTRDefaultsOff(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("RESEARCH_PANEL_CONFIRM_ABOVE_COST_USD", "")
	t.Setenv("MRTR_STATE_KEY", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ResearchPanel.ConfirmAboveCostUSD != 0 || cfg.MRTRStateKey != "" {
		t.Errorf("defaults must be off: %v %q", cfg.ResearchPanel.ConfirmAboveCostUSD, cfg.MRTRStateKey)
	}
}

func TestLoadBindAddr(t *testing.T) {
	for _, tc := range []struct {
		env     string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"127.0.0.1", "127.0.0.1", false},
		{" ::1 ", "::1", false},
		{"localhost", "localhost", false},
		{"0.0.0.0", "0.0.0.0", false},
		{"not an address", "", true},
		{"example.com", "", true}, // a name could resolve to a public interface; require an IP literal
	} {
		t.Run(tc.env, func(t *testing.T) {
			setRequiredEnv(t)
			t.Setenv("BIND_ADDR", tc.env)
			cfg, err := Load()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Load error = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && cfg.BindAddr != tc.want {
				t.Errorf("BindAddr = %q, want %q", cfg.BindAddr, tc.want)
			}
			if err != nil && !strings.Contains(err.Error(), "BIND_ADDR") {
				t.Errorf("error should name BIND_ADDR: %v", err)
			}
		})
	}
}
