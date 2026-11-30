package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/cache"
	"github.com/zoharbabin/web-researcher-mcp/internal/consent"
	"github.com/zoharbabin/web-researcher-mcp/internal/datasubject"
	"github.com/zoharbabin/web-researcher-mcp/internal/metrics"
	"github.com/zoharbabin/web-researcher-mcp/internal/ratelimit"
	"github.com/zoharbabin/web-researcher-mcp/internal/session"
	"github.com/zoharbabin/web-researcher-mcp/internal/workspace"
)

type Config struct {
	Name    string
	Version string
	Logger  *slog.Logger
	// CompletionHandler, when non-nil, serves MCP completion/complete requests
	// (argument autocompletion, e.g. lens/provider names — #193). Setting it
	// makes the SDK advertise the completions capability automatically. Nil
	// leaves completion unsupported (the prior behavior).
	CompletionHandler func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error)
	// SetCacheable sets ttlMs and cacheScope on discover, list and
	// resources/read results (MCP 2026-07-28). Nil leaves the SDK default
	// (ttlMs 0, scope public).
	SetCacheable func(context.Context, mcp.Request, *mcp.Cacheable)
}

type HTTPConfig struct {
	Port           int
	Version        string
	Auth           *auth.Middleware
	RateLimiter    *ratelimit.Limiter
	AllowedOrigins []string
	Metrics        *metrics.Collector
	AdminKey       string
	// AdminKeyPrev, when set, is accepted alongside AdminKey for a rotation
	// grace period (#488) — mirrors CACHE_ENCRYPTION_KEY_PREV's zero-downtime
	// pattern. Empty (default) disables it; every use is logged.
	AdminKeyPrev string
	Cache        cache.Cache
	Sessions     session.Manager
	// DataSubjects fans GDPR access/erasure requests out to every registered
	// per-user store (#85). Nil disables the /admin/data endpoints.
	DataSubjects *datasubject.Registry
	// Consent records/verifies/honors consent (#89); backs the consent admin
	// endpoints. Nil (or a Noop) means consent management is inert.
	Consent consent.Manager
	// Workspaces backs the host-driven membership admin API (#96). Nil disables
	// the /admin/workspace/members endpoints (the host's control-plane hook).
	Workspaces workspace.Store
	// Auditor records data.export/data.erasure/consent.* events for the admin
	// data-subject and consent endpoints.
	Auditor audit.Auditor
	// Health supplies the live provider/breaker snapshot for the operator
	// dashboard's /dashboard/data endpoint (#87). Nil (single-provider / no
	// routing) simply omits the health panel; the rest of the dashboard works.
	Health HealthSnapshotter

	// CORSStrict, when true (the default), makes an empty AllowedOrigins deny all
	// cross-origin requests (fail-closed). When false, an empty AllowedOrigins
	// keeps the legacy permissive reflect-any-Origin behavior. See docs/MIGRATION.md.
	CORSStrict bool

	// HTTP-server hardening knobs (C1/C2/H4). All ignored in STDIO mode since
	// ServeHTTP only runs when Port>0. Defaults are permissive; WriteTimeout=0
	// in particular keeps long scrape/research responses from being truncated.
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	// ShutdownTimeout bounds the graceful drain of in-flight requests on
	// SIGINT/SIGTERM. Zero falls back to defaultShutdownTimeout (30s). After the
	// budget, any still-running connections are force-closed.
	ShutdownTimeout time.Duration
	MaxHeaderBytes  int
	MaxRequestBody  int
	// PublicURL is the canonical public URL of the MCP endpoint (for example
	// https://mcp.example.com/mcp). It becomes the remote in the Server Card.
	// Empty publishes a card without remotes.
	PublicURL string
	// BindAddr is the interface to listen on (for example 127.0.0.1). Empty
	// listens on all interfaces, which containers need.
	BindAddr          string
	CSP               string
	ReferrerPolicy    string
	PermissionsPolicy string
}

type Server struct {
	mcpServer *mcp.Server
}

func New(cfg Config) *Server {
	mcpServer := mcp.NewServer(
		&mcp.Implementation{
			Name:    cfg.Name,
			Version: cfg.Version,
		},
		&mcp.ServerOptions{
			Logger:            cfg.Logger,
			CompletionHandler: cfg.CompletionHandler,
			SetCacheable:      cfg.SetCacheable,
			// Declare exactly what we serve. A non-nil value replaces the SDK
			// default, which advertised the deprecated logging capability and
			// listChanged:true. We never send list-changed notifications: the
			// HTTP transport is stateless and the sets are fixed per process.
			// completions is still added by the SDK when CompletionHandler is set.
			Capabilities: &mcp.ServerCapabilities{
				Tools:     &mcp.ToolCapabilities{},
				Prompts:   &mcp.PromptCapabilities{},
				Resources: &mcp.ResourceCapabilities{},
			},
		},
	)

	return &Server{mcpServer: mcpServer}
}

func (s *Server) MCP() *mcp.Server {
	return s.mcpServer
}

func (s *Server) RunSTDIO(ctx context.Context) error {
	return s.mcpServer.Run(ctx, &mcp.StdioTransport{})
}

// Handler builds the full HTTP handler (MCP endpoint, health, metrics, admin,
// dashboard) with the middleware chain applied. ServeHTTP serves it; tests
// call it directly so they exercise the real wiring.
func (s *Server) Handler(cfg HTTPConfig) http.Handler {
	// Stateless: multi-replica HTTP deployments have no shared session store
	// (the SDK's session map is per-process, in-memory only), so a client's
	// follow-up request can land on a different pod than its `initialize` and
	// get a spurious "session not found". Stateless mode drops the Mcp-Session-Id
	// requirement entirely rather than pinning clients to one pod (session
	// affinity concentrates load onto a single backend, which is also an easier
	// DDoS target, and still breaks on HPA scale-down/rollout). This server
	// never sends server-initiated push (no sampling, elicitation, or list-
	// changed/progress notifications), so stateless mode costs no functionality.
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return s.mcpServer
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// Idle POST streams (slow research calls) get an SSE comment this often
		// so reverse proxies do not drop them. Same as the SDK default, set
		// explicitly so an SDK change cannot silently alter it.
		StreamKeepAlive: streamKeepAlive,
	})

	mux := http.NewServeMux()

	// /mcp and /admin carry request bodies; cap them with MaxBytesReader (C2) so
	// an oversized POST is rejected with 413 before it can exhaust memory. A
	// non-positive cap disables the limit (passthrough).
	// Register the exact path and the subtree: with only "/mcp/" the mux answers
	// POST /mcp with a redirect, which some clients do not follow. The spec wants
	// a single endpoint that accepts POST, so /mcp is canonical and /mcp/ stays
	// for existing client configs.
	mcpHandler := noProxyBuffering(originGuard(cfg.AllowedOrigins, cfg.CORSStrict, maxBytes(cfg.MaxRequestBody, cfg.Auth.Wrap(cfg.RateLimiter.Wrap(handler)))))
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/mcp/", mcpHandler)

	// Server Card (extension io.modelcontextprotocol/server-card): public and
	// static, so it is registered ahead of auth and the Origin check. The more
	// specific pattern wins over the "/mcp/" subtree above.
	mux.Handle("GET "+serverCardPath, serverCardHandler(cfg.Version, cfg.PublicURL))
	mux.Handle("OPTIONS "+serverCardPath, serverCardPreflight())

	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("GET /health/ready", readinessHandler(cfg.Health))

	mux.Handle("GET /metrics", cfg.Metrics.HTTPHandler())

	if cfg.AdminKey != "" {
		// Operator dashboard (#87): the page itself is an inert shell (no data,
		// no secrets) that prompts for the admin key client-side; its data
		// endpoint is admin-gated exactly like /admin/*. Registered only when an
		// admin key exists (parity with the other operator surfaces); STDIO mode
		// never reaches ServeHTTP, so it is HTTP-only by construction.
		mux.Handle("GET /dashboard", handleDashboard(cfg.Version))
		mux.Handle("GET /dashboard/data", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleDashboardData(cfg.Version, cfg.Metrics, cfg.Sessions, cfg.RateLimiter, cfg.Health))))

		mux.Handle("DELETE /admin/cache", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminFlushCache(cfg.Cache))))
		mux.Handle("DELETE /admin/sessions", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminFlushSessions(cfg.Sessions))))
		mux.Handle("GET /admin/analytics", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminTenantAnalytics(cfg.Metrics))))
		if cfg.DataSubjects != nil {
			mux.Handle("GET /admin/data", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminDataExport(cfg.DataSubjects, cfg.Auditor))))
			mux.Handle("DELETE /admin/data", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminDataErasure(cfg.DataSubjects, cfg.Consent, cfg.Auditor))))
		}
		if cfg.Consent != nil {
			mux.Handle("POST /admin/consent", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminConsentRecord(cfg.Consent, cfg.Auditor))))
			mux.Handle("GET /admin/consent", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminConsentQuery(cfg.Consent))))
		}
		if cfg.Workspaces != nil {
			mux.Handle("POST /admin/workspace/members", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminWorkspaceMember(cfg.Workspaces, cfg.Auditor, true))))
			mux.Handle("DELETE /admin/workspace/members", maxBytes(cfg.MaxRequestBody, adminAuth(cfg.AdminKey, cfg.AdminKeyPrev, cfg.Auditor, handleAdminWorkspaceMember(cfg.Workspaces, cfg.Auditor, false))))
		}
	}

	// RFC 9728 protected resource metadata, served only when OAuth is on. This
	// server is a resource server, not an authorization server, so it publishes
	// no authorization server metadata of its own.
	for _, p := range cfg.Auth.MetadataPaths() {
		mux.Handle("GET "+p, cfg.Auth.MetadataHandler())
	}

	// Middleware chain (outermost first): per-IP rate limit guards the flood
	// before any other work, then request-ID ingress establishes correlation,
	// then security headers and CORS, then routing. WrapIP is OUTERMOST so an
	// unauthenticated flood is shed before it reaches auth or the mux.
	var root http.Handler = mux
	root = securityHeaders(securityHeadersConfig{
		csp:               cfg.CSP,
		referrerPolicy:    cfg.ReferrerPolicy,
		permissionsPolicy: cfg.PermissionsPolicy,
	}, corsMiddleware(cfg.AllowedOrigins, cfg.CORSStrict, root))
	root = requestIDMiddleware(cfg.RateLimiter, root)
	root = cfg.RateLimiter.WrapIP(root)
	return root
}

func (s *Server) ServeHTTP(ctx context.Context, cfg HTTPConfig) error {
	root := s.Handler(cfg)

	httpServer := &http.Server{
		Addr:              listenAddr(cfg),
		Handler:           root,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}

	// #nosec G118 -- the drain context is detached from ctx by design: ctx is
	// already cancelled (that cancellation triggered this shutdown), so deriving
	// the drain budget from it would expire immediately and drain nothing.
	go func() {
		<-ctx.Done()
		// Graceful drain: stop accepting new connections and let in-flight
		// requests (long scrapes, search_and_scrape, sequential_search, browser
		// fetches) finish within the budget before force-closing — the behavior
		// docs/DEPLOYMENT.md promises. On drain timeout, fall back to a hard Close.
		drainTimeout := cfg.ShutdownTimeout
		if drainTimeout <= 0 {
			drainTimeout = defaultShutdownTimeout
		}
		// The drain context MUST be detached from ctx: ctx is already cancelled
		// (its cancellation is what triggered this shutdown), so deriving from it
		// would give an already-expired deadline and drain nothing. A fresh
		// background context bounded by drainTimeout is the intended behavior.
		drainCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		if err := httpServer.Shutdown(drainCtx); err != nil {
			_ = httpServer.Close()
		}
	}()

	if err := httpServer.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// defaultShutdownTimeout is the in-flight-drain budget when HTTPConfig.ShutdownTimeout
// is unset — matches the 30s drain documented in docs/DEPLOYMENT.md.
const defaultShutdownTimeout = 30 * time.Second

// streamKeepAlive is the interval for SSE keep-alive comments on idle POST streams.
const streamKeepAlive = 30 * time.Second

// readinessHandler serves GET /health/ready. Unlike /health/live (a degraded-but-
// alive process must NOT be killed, so liveness stays static 200), readiness
// reflects whether the pod can actually serve a query: when multi-provider
// routing is configured and EVERY provider's circuit breaker is open, no search
// can succeed, so the pod should be pulled from the load balancer with a 503.
//
// health is the same HealthSnapshotter the operator dashboard uses (backed by
// search.Router.Health()). The server package stays decoupled from search by
// reading the snapshot's "status" field out of its JSON form rather than
// importing the concrete type:
//   - health == nil (single-provider / no routing): always 200 — there is no
//     breaker ladder to gate on and the process is ready by construction.
//   - status == "unhealthy" (all breakers open): 503.
//   - status "healthy" / "degraded" (some provider can serve): 200. "degraded"
//     stays ready — fallback providers still serve.
//
// The body is the aggregate status only (`{"status":"…"}`); the per-provider
// breaker list is NOT echoed here (this route is unauthenticated — topology stays
// behind the admin-gated dashboard / diagnostics:// resource).
func readinessHandler(health HealthSnapshotter) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if health == nil {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "ready")
			return
		}
		body, err := json.Marshal(health.Health())
		if err != nil {
			// A snapshot that won't marshal is itself a fault — fail ready-closed.
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"status":"unhealthy"}`)
			return
		}
		// Probes are UNAUTHENTICATED, so the response echoes only the aggregate
		// status — never the provider/breaker list (operator topology). The full
		// snapshot stays behind the admin-gated dashboard / diagnostics:// resource.
		aggregate := readinessStatus(body)
		httpStatus := http.StatusOK
		if aggregate == "unhealthy" {
			httpStatus = http.StatusServiceUnavailable
		}
		if aggregate == "" {
			aggregate = "ready"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(httpStatus)
		fmt.Fprintf(w, `{"status":%q}`, aggregate)
	}
}

// readinessStatus extracts the aggregate "status" string from a marshaled health
// snapshot. Decoupling shim: the server package never imports search, so it reads
// the field that search.HealthSnapshot.Status (and resources.fakeHealth) both
// emit. An absent/unparsable status is treated as non-unhealthy (ready) — the
// 503 path fires only on an explicit "unhealthy".
func readinessStatus(snapshotJSON []byte) string {
	var probe struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(snapshotJSON, &probe); err != nil {
		return ""
	}
	return probe.Status
}

// maxBytes wraps next so request bodies larger than limit bytes are rejected
// (the wrapped handler's Read returns an error the SDK surfaces as 413). A
// non-positive limit disables the cap entirely.
func maxBytes(limit int, next http.Handler) http.Handler {
	if limit <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, int64(limit))
		}
		next.ServeHTTP(w, r)
	})
}

// maxRequestIDLen bounds an adopted inbound request ID so a hostile client
// cannot bloat logs/headers with an unbounded correlation value.
const maxRequestIDLen = 200

// requestIDMiddleware establishes a request correlation ID for every request
// (H6). It adopts a sane inbound X-Request-Id, falling back to the trace-id
// segment of a W3C traceparent header, and otherwise generates a fresh UUIDv4.
// Adopted values are CRLF-stripped and length-clamped so they cannot inject
// response headers or bloat logs. The chosen ID is stored on the context via
// auth.ContextKeyRequestID (for audit correlation) and echoed back on the
// response as X-Request-Id.
func requestIDMiddleware(rl *ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := sanitizeRequestID(r.Header.Get("X-Request-Id"))
		if id == "" {
			id = sanitizeRequestID(traceparentID(r.Header.Get("traceparent")))
		}
		if id == "" {
			id = newUUIDv4()
		}
		w.Header().Set("X-Request-Id", id)
		ctx := context.WithValue(r.Context(), auth.ContextKeyRequestID, id)
		// Attach the proxy-aware client IP (one source of truth with the rate
		// limiter) so audit events are attributable beyond the request ID.
		if rl != nil {
			ctx = context.WithValue(ctx, auth.ContextKeySourceIP, rl.ClientIP(r))
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sanitizeRequestID strips CR/LF (header-injection guard) and trims whitespace,
// then clamps the result to maxRequestIDLen runes.
func sanitizeRequestID(s string) string {
	s = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(s))
	if len(s) > maxRequestIDLen {
		s = s[:maxRequestIDLen]
	}
	return s
}

// traceparentID extracts the 32-hex trace-id field from a W3C traceparent
// header ("version-traceid-spanid-flags"), or "" if the header is malformed.
func traceparentID(tp string) string {
	if tp == "" {
		return ""
	}
	parts := strings.Split(tp, "-")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// newUUIDv4 generates a random RFC 4122 version-4 UUID using crypto/rand. On the
// (practically impossible) event rand.Read fails, it returns a zero-UUID rather
// than panicking, keeping the request path values-not-panics.
func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// securityHeadersConfig holds the configurable response security headers. An
// empty value for any field omits the corresponding header.
type securityHeadersConfig struct {
	csp               string
	referrerPolicy    string
	permissionsPolicy string
}

func securityHeaders(cfg securityHeadersConfig, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cache-Control", "no-store")
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		if cfg.csp != "" {
			h.Set("Content-Security-Policy", cfg.csp)
		}
		if cfg.referrerPolicy != "" {
			h.Set("Referrer-Policy", cfg.referrerPolicy)
		}
		if cfg.permissionsPolicy != "" {
			h.Set("Permissions-Policy", cfg.permissionsPolicy)
		}
		next.ServeHTTP(w, r)
	})
}

// noProxyBuffering tells reverse proxies (nginx and similar) not to buffer
// responses from the MCP endpoint. The spec says servers SHOULD send
// "X-Accel-Buffering: no" when they start an SSE stream, so progress
// notifications reach the client as they happen. It is harmless on JSON replies.
func noProxyBuffering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Accel-Buffering", "no")
		next.ServeHTTP(w, r)
	})
}

// listenAddr is host:port, or :port when no bind address is set.
func listenAddr(cfg HTTPConfig) string {
	return net.JoinHostPort(cfg.BindAddr, strconv.Itoa(cfg.Port))
}

// originGuard rejects a request whose Origin header is present and not allowed
// with 403 Forbidden, as the MCP Streamable HTTP spec requires on the endpoint.
// It runs before auth and rate limiting.
//
//   - No Origin header: allowed. Non-browser clients do not send one.
//   - Origin listed in allowedOrigins, or "*" listed: allowed.
//   - Origin host equals the request Host (same-origin browser call): allowed.
//   - Empty allowedOrigins with strict=false: allowed (the legacy permissive
//     CORS_STRICT=false mode; documented in docs/MIGRATION.md).
//   - Anything else, including the opaque "null" origin: 403.
func originGuard(allowedOrigins []string, strict bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" || originAllowed(origin, r.Host, allowedOrigins, strict) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "forbidden origin", http.StatusForbidden)
	})
}

func originAllowed(origin, host string, allowedOrigins []string, strict bool) bool {
	for _, o := range allowedOrigins {
		if o == "*" || o == origin {
			return true
		}
	}
	if len(allowedOrigins) == 0 && !strict {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

// corsMiddleware reflects an allowed Origin. With a non-empty allowedOrigins it
// reflects only listed origins (or any when "*" is listed). With an empty
// allowedOrigins the behavior depends on strict: when strict is false (default)
// it preserves the permissive reflect-any-Origin behavior; when strict is true
// it denies all cross-origin requests (fail-closed). It never reflects the
// literal "*" together with credentials.
func corsMiddleware(allowedOrigins []string, strict bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			allowed := len(allowedOrigins) == 0 && !strict
			for _, o := range allowedOrigins {
				if o == "*" || o == origin {
					allowed = true
					break
				}
			}
			if allowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Admin-Key")
				w.Header().Set("Access-Control-Max-Age", "86400")
			}
		}

		if r.Method == http.MethodOptions && r.URL.Path != serverCardPath {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// adminAuth gates a handler behind X-Admin-Key. prevKey is optional
// (empty disables it) and, when set, is accepted alongside key for a
// rotation grace period (#488) — the same dual-key pattern already used for
// CACHE_ENCRYPTION_KEY_PREV, applied here to the stateless admin key so
// rotating it never produces a hard cutover for in-flight automation. Every
// use of prevKey is logged (slog.Warn + an audit event) so an operator can
// tell when it is safe to remove it.
// sanitizeLogValue strips CR/LF from a value before it reaches a log line, so
// a crafted request path can't forge additional log entries (CWE-117).
func sanitizeLogValue(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	return strings.ReplaceAll(s, "\n", "")
}

func adminAuth(key, prevKey string, auditor audit.Auditor, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get("X-Admin-Key")
		if subtle.ConstantTimeCompare([]byte(provided), []byte(key)) == 1 {
			handler(w, r)
			return
		}
		if prevKey != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(prevKey)) == 1 {
			slog.Warn("admin request authenticated with ADMIN_API_KEY_PREV; rotate remaining clients off it", "path", sanitizeLogValue(r.URL.Path))
			if auditor != nil {
				ev := audit.NewEvent("auth.admin_key_prev_used", auth.TenantIDFromContext(r.Context()), auth.UserIDFromContext(r.Context()))
				ev.Success = true
				ev.SourceIP = auth.SourceIPFromContext(r.Context())
				if rid := auth.RequestIDFromContext(r.Context()); rid != "" {
					ev.RequestID = rid
				}
				ev.Metadata = map[string]any{"path": sanitizeLogValue(r.URL.Path)}
				auditor.Log(ev)
			}
			handler(w, r)
			return
		}
		// Admin-key guessing is a high-value attack — make it detectable.
		if auditor != nil {
			ev := audit.NewEvent("auth.failure", auth.TenantIDFromContext(r.Context()), auth.UserIDFromContext(r.Context()))
			ev.Success = false
			ev.ErrorCode = "admin_key_invalid"
			ev.SourceIP = auth.SourceIPFromContext(r.Context())
			if rid := auth.RequestIDFromContext(r.Context()); rid != "" {
				ev.RequestID = rid
			}
			ev.Metadata = map[string]any{"path": sanitizeLogValue(r.URL.Path)}
			auditor.Log(ev)
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
}

func handleAdminFlushCache(c cache.Cache) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if c != nil {
			c.Flush()
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "cache flushed")
	}
}

func handleAdminFlushSessions(mgr session.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if mgr != nil {
			mgr.DeleteAll()
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "sessions flushed")
	}
}

// handleAdminTenantAnalytics serves per-tenant AGGREGATE usage metrics (#91)
// for billing and capacity planning. Aggregate-only — counts, rates, and
// latency keyed by tenant_id, never per-query or per-user content. Optional
// ?tenant_id= filters to one tenant. Operator-gated by the admin key.
func handleAdminTenantAnalytics(m *metrics.Collector) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if m == nil {
			http.Error(w, "metrics disabled", http.StatusServiceUnavailable)
			return
		}
		stats := m.GetTenantStats(r.URL.Query().Get("tenant_id"))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"tenants": stats})
	}
}

// writeJSON writes v as JSON with no-store, used by the admin data endpoints.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handleAdminDataExport implements GDPR Art. 15/20 (access + portability): a
// JSON export of everything held for a (tenant_id, user_id) subject, fanned
// across all registered namespaces (#85). tenant_id is required; user_id is
// optional (tenant-only stores like sessions ignore it). Cross-tenant access is
// impossible — the export targets exactly the requested tenant_id.
func handleAdminDataExport(reg *datasubject.Registry, auditor audit.Auditor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenantID := r.URL.Query().Get("tenant_id")
		userID := r.URL.Query().Get("user_id")
		if tenantID == "" {
			http.Error(w, "tenant_id is required", http.StatusBadRequest)
			return
		}
		result := reg.Export(r.Context(), datasubject.Subject{TenantID: tenantID, UserID: userID})
		if auditor != nil {
			ev := audit.NewEvent("data.export", tenantID, userID)
			ev.Metadata = map[string]any{"namespaces": reg.Namespaces()}
			auditor.Log(ev)
		}
		writeJSON(w, http.StatusOK, result)
	}
}

// handleAdminDataErasure implements GDPR Art. 17 (erasure): purges everything
// held for a (tenant_id, user_id) subject across all registered namespaces, and
// withdraws any consent for that subject so processing cannot silently resume.
// It records an erasure audit event of the action itself.
func handleAdminDataErasure(reg *datasubject.Registry, consentMgr consent.Manager, auditor audit.Auditor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenantID := r.URL.Query().Get("tenant_id")
		userID := r.URL.Query().Get("user_id")
		if tenantID == "" {
			http.Error(w, "tenant_id is required", http.StatusBadRequest)
			return
		}
		subject := datasubject.Subject{TenantID: tenantID, UserID: userID}
		result := reg.Erase(r.Context(), subject)

		// Withdraw consent for every purpose so a later request cannot resume
		// processing against erased data (erasure implies consent revocation).
		if consentMgr != nil && userID != "" && userID != "anonymous" {
			now := time.Now().UTC().Format(time.RFC3339)
			for _, p := range consent.AllPurposes {
				_ = consentMgr.Withdraw(r.Context(), tenantID, userID, p, now)
			}
		}

		if auditor != nil {
			ev := audit.NewEvent("data.erasure", tenantID, userID)
			ev.Metadata = map[string]any{"deleted": result.Deleted}
			auditor.Log(ev)
		}
		writeJSON(w, http.StatusOK, result)
	}
}

// consentRequest is the POST /admin/consent body: record a grant or withdrawal
// asserted by the host on the user's behalf.
type consentRequest struct {
	TenantID     string `json:"tenant_id"`
	UserID       string `json:"user_id"`
	Purpose      string `json:"purpose"`
	Granted      bool   `json:"granted"`
	TermsVersion string `json:"terms_version,omitempty"`
}

// handleAdminConsentRecord records a host-asserted consent decision (#89). The
// server verifies/records/honors; it does not collect consent UI-side.
func handleAdminConsentRecord(mgr consent.Manager, auditor audit.Auditor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req consentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if req.TenantID == "" || req.UserID == "" || req.Purpose == "" {
			http.Error(w, "tenant_id, user_id, and purpose are required", http.StatusBadRequest)
			return
		}
		purpose := consent.Purpose(req.Purpose)
		if !purpose.Valid() {
			http.Error(w, "unknown purpose", http.StatusBadRequest)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		rec := consent.Record{
			TenantID: req.TenantID, UserID: req.UserID, Purpose: purpose,
			Granted: req.Granted, TermsVer: req.TermsVersion, DecidedAt: now,
			DecidedFrom: "admin_api",
		}
		if err := mgr.Record(r.Context(), rec); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if auditor != nil {
			evType := consent.EventGrant
			if !req.Granted {
				evType = consent.EventWithdraw
			}
			ev := audit.NewEvent(evType, req.TenantID, req.UserID)
			ev.Metadata = map[string]any{"purpose": req.Purpose, "granted": req.Granted}
			auditor.Log(ev)
		}
		writeJSON(w, http.StatusOK, rec)
	}
}

// handleAdminConsentQuery returns the current consent decision for a subject +
// purpose, or 404 if none recorded.
func handleAdminConsentQuery(mgr consent.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		tenantID, userID, purpose := q.Get("tenant_id"), q.Get("user_id"), consent.Purpose(q.Get("purpose"))
		if tenantID == "" || userID == "" || !purpose.Valid() {
			http.Error(w, "tenant_id, user_id, and a valid purpose are required", http.StatusBadRequest)
			return
		}
		rec, ok := mgr.Query(r.Context(), tenantID, userID, purpose)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"found": false})
			return
		}
		writeJSON(w, http.StatusOK, rec)
	}
}

// workspaceMemberRequest is the body for the host-driven membership API (#96):
// the host owns WHO belongs to a workspace; the server enforces the check.
type workspaceMemberRequest struct {
	WorkspaceID string `json:"workspace_id"`
	TenantID    string `json:"tenant_id"`
	UserID      string `json:"user_id"`
}

// handleAdminWorkspaceMember adds (add=true) or removes a workspace member.
// This is the thin control-plane hook the host's RBAC drives — the server does
// not own membership policy, only enforces the resulting checks. Audited.
func handleAdminWorkspaceMember(store workspace.Store, auditor audit.Auditor, add bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req workspaceMemberRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if req.WorkspaceID == "" || req.TenantID == "" || req.UserID == "" {
			http.Error(w, "workspace_id, tenant_id, and user_id are required", http.StatusBadRequest)
			return
		}
		m := workspace.Member{TenantID: req.TenantID, UserID: req.UserID}
		var err error
		evType := "workspace.member.add"
		if add {
			err = store.AddMember(r.Context(), req.WorkspaceID, m)
		} else {
			err = store.RemoveMember(r.Context(), req.WorkspaceID, m)
			evType = "workspace.member.remove"
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if auditor != nil {
			ev := audit.NewEvent(evType, req.TenantID, req.UserID)
			ev.Metadata = map[string]any{"workspace_id": req.WorkspaceID}
			auditor.Log(ev)
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	}
}
