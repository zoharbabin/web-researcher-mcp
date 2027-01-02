package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"

	"github.com/zoharbabin/web-researcher-mcp/internal/audit"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
	"github.com/zoharbabin/web-researcher-mcp/internal/persist"
)

type contextKey string

const (
	ContextKeyTenantID  contextKey = "tenantID"
	ContextKeyUserID    contextKey = "userID"
	ContextKeySessionID contextKey = "sessionID"
	ContextKeyScopes    contextKey = "scopes"
	ContextKeyRequestID contextKey = "requestID"
	ContextKeySourceIP  contextKey = "sourceIP"
)

// Middleware provides JWT-based authentication for HTTP handlers.
type Middleware struct {
	config     config.OAuthConfig
	jwksCache  *jwksCache
	revoked    *revocationStore
	httpClient *http.Client
	stopCh     chan struct{}
	auditor    audit.Auditor // optional; nil-safe via auditFailure
}

// WithAuditor attaches an audit sink so authentication/authorization rejections
// emit an "auth.failure" event (token spray / admin-key guessing become
// detectable). Returns the receiver for fluent wiring. Passing nil (or never
// calling this) keeps the zero-config behavior — no auditing. Never logs token
// material; only the reason, SourceIP, and the request's correlation ID.
func (m *Middleware) WithAuditor(a audit.Auditor) *Middleware {
	m.auditor = a
	return m
}

// auditFailure emits a single auth.failure event. Nil-safe: a no-op when no
// auditor is wired. reason is a short, non-sensitive cause (never the token).
func (m *Middleware) auditFailure(r *http.Request, reason string) {
	if m.auditor == nil {
		return
	}
	ctx := r.Context()
	ev := audit.NewEvent("auth.failure", TenantIDFromContext(ctx), UserIDFromContext(ctx))
	ev.Success = false
	ev.ErrorCode = reason
	ev.SourceIP = SourceIPFromContext(ctx)
	if rid := RequestIDFromContext(ctx); rid != "" {
		ev.RequestID = rid
	}
	m.auditor.Log(ev)
}

// NewMiddleware creates a new auth middleware. If the config has a non-empty
// IssuerURL, it starts a background goroutine to refresh JWKS periodically.
func NewMiddleware(cfg config.OAuthConfig) *Middleware {
	return NewMiddlewareWithStore(cfg, nil)
}

// NewMiddlewareWithStore is like NewMiddleware but backs the token-revocation
// set with a persist.Store so revocations survive restarts (H2). Passing a nil
// store keeps the pure in-memory zero-config behavior. The in-memory set always
// remains authoritative for the running process; the store adds durability and
// is consulted as an additional source of truth on each check.
func NewMiddlewareWithStore(cfg config.OAuthConfig, store persist.Store) *Middleware {
	refreshInterval := cfg.JWKSRefreshInterval
	if refreshInterval == 0 {
		refreshInterval = 1 * time.Hour
	}

	m := &Middleware{
		config:    cfg,
		jwksCache: newJWKSCache(),
		revoked:   newRevocationStore(store),
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: netenv.NewTransport(netenv.TransportOptions{}),
		},
		stopCh: make(chan struct{}),
	}

	if cfg.IssuerURL != "" {
		go m.refreshLoop(refreshInterval)
	}

	return m
}

// Stop terminates the background JWKS refresh goroutine.
func (m *Middleware) Stop() {
	close(m.stopCh)
}

// RevokeToken adds a JTI to the revocation set. The expiry parameter indicates
// when the token would naturally expire, so the revocation entry can be cleaned up.
func (m *Middleware) RevokeToken(jti string, expiry time.Time) {
	m.revoked.add(jti, expiry)
}

func (m *Middleware) Wrap(next http.Handler) http.Handler {
	if m.config.IssuerURL == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), ContextKeyTenantID, "default")
			ctx = context.WithValue(ctx, ContextKeyUserID, "anonymous")
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			m.auditFailure(r, "missing_authorization_header")
			m.reject(w, http.StatusUnauthorized, "", m.config.RequiredScopes)
			return
		}

		token := strings.TrimPrefix(authHeader, "Bearer ")
		if token == authHeader {
			m.auditFailure(r, "invalid_authorization_scheme")
			m.reject(w, http.StatusUnauthorized, "", m.config.RequiredScopes)
			return
		}

		claims, err := m.validateToken(token)
		if err != nil {
			m.auditFailure(r, "invalid_token")
			slog.Debug("access token rejected", "reason", err.Error()) // never the token itself
			m.reject(w, http.StatusUnauthorized, "invalid_token", m.config.RequiredScopes)
			return
		}

		// Scope check at the HTTP layer so the client gets a 403 with an
		// insufficient_scope challenge (spec). The tool name comes from the
		// Mcp-Name header, which the transport rejects if it differs from the
		// request body (HeaderMismatch), so it cannot be used to dodge the
		// check. The tools/call gate in main.go stays as the backstop for
		// clients that send no headers (2025-11-25 and older).
		if r.Header.Get("Mcp-Method") == "tools/call" {
			if name := r.Header.Get("Mcp-Name"); name != "" {
				if needed := m.scopesNeeded(claims.Scopes, name); len(needed) > 0 {
					m.auditFailure(r, "insufficient_scope")
					m.reject(w, http.StatusForbidden, "insufficient_scope", needed)
					return
				}
			}
		}

		ctx := r.Context()
		ctx = context.WithValue(ctx, ContextKeyTenantID, claims.TenantID)
		ctx = context.WithValue(ctx, ContextKeyUserID, claims.UserID)
		if claims.SessionID != "" {
			ctx = context.WithValue(ctx, ContextKeySessionID, claims.SessionID)
		}
		// Always attach the parsed scopes (possibly empty) so the downstream
		// tools/call scope gate can distinguish "no scope claim" (allow) from
		// "scope claim present but insufficient" (reject).
		ctx = context.WithValue(ctx, ContextKeyScopes, claims.Scopes)

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Claims holds the extracted identity from a validated JWT.
type Claims struct {
	TenantID  string
	UserID    string
	SessionID string
	// Scopes holds the union of the space-delimited "scope" claim and the
	// array "scp" claim. Nil/empty means the token carried no scope claim.
	Scopes []string
}

// validateToken performs full RS256 JWT validation.
func (m *Middleware) validateToken(rawToken string) (*Claims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed JWT: expected 3 parts")
	}

	header, err := m.parseAndVerifyHeader(parts[0])
	if err != nil {
		return nil, err
	}

	if err := m.verifySignature(header, parts); err != nil {
		return nil, err
	}

	payload, err := m.parsePayload(parts[1])
	if err != nil {
		return nil, err
	}

	if err := m.validateClaims(payload); err != nil {
		return nil, err
	}

	return m.extractClaims(payload), nil
}

func (m *Middleware) parseAndVerifyHeader(encoded string) (*jwtHeader, error) {
	headerJSON, err := base64URLDecode(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode header: %w", err)
	}

	var header jwtHeader
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return nil, fmt.Errorf("parse header: %w", err)
	}

	// Allow-list, never a deny-list: "none" and every HMAC algorithm fall
	// through to the error, which defeats algorithm-confusion attacks.
	switch header.Alg {
	case algRS256, algPS256, algES256:
	default:
		return nil, fmt.Errorf("unsupported algorithm: %s", header.Alg)
	}

	return &header, nil
}

func (m *Middleware) verifySignature(header *jwtHeader, parts []string) error {
	key, err := m.jwksCache.getKey(header.Kid)
	if err != nil {
		if fetchErr := m.fetchJWKS(); fetchErr != nil {
			return fmt.Errorf("fetch JWKS: %w", fetchErr)
		}
		key, err = m.jwksCache.getKey(header.Kid)
		if err != nil {
			return fmt.Errorf("key not found: %s", header.Kid)
		}
	}
	// The key's type and any alg the JWKS pinned must agree with the token's
	// alg. Without this a token could name a weaker algorithm than the key
	// was published for.
	if !key.allows(header.Alg) {
		return fmt.Errorf("key %q cannot verify algorithm %s", header.Kid, header.Alg)
	}

	signature, err := base64URLDecode(parts[2])
	if err != nil {
		return fmt.Errorf("decode signature: %w", err)
	}

	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := key.verify(header.Alg, hash[:], signature); err != nil {
		return errors.New("invalid signature")
	}

	return nil
}

func (m *Middleware) parsePayload(encoded string) (*jwtPayload, error) {
	payloadJSON, err := base64URLDecode(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}

	var payload jwtPayload
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		return nil, fmt.Errorf("parse payload: %w", err)
	}

	return &payload, nil
}

func (m *Middleware) validateClaims(payload *jwtPayload) error {
	now := time.Now().Unix()

	if payload.Exp == 0 {
		return errors.New("missing exp claim")
	}
	if now > payload.Exp {
		return errors.New("token expired")
	}
	if payload.Iat != 0 && payload.Iat > now+60 {
		return errors.New("token issued in the future")
	}
	if payload.Nbf != 0 && now < payload.Nbf-60 {
		return errors.New("token not yet valid")
	}
	if payload.Iss != m.config.IssuerURL {
		return fmt.Errorf("issuer mismatch: got %q, want %q", payload.Iss, m.config.IssuerURL)
	}
	if !payload.hasAudience(m.config.Audience) {
		return fmt.Errorf("audience mismatch: %q not in %v", m.config.Audience, payload.Aud)
	}
	if payload.Jti != "" && m.revoked.isRevoked(payload.Jti) {
		return errors.New("token has been revoked")
	}

	return nil
}

func (m *Middleware) extractClaims(payload *jwtPayload) *Claims {
	claims := &Claims{
		TenantID:  payload.TenantID,
		UserID:    payload.Sub,
		SessionID: payload.SessionID,
		Scopes:    payload.scopes(),
	}

	if claims.TenantID == "" {
		claims.TenantID = "default"
	}
	if claims.UserID == "" {
		claims.UserID = "anonymous"
	}

	return claims
}

// refreshLoop periodically fetches fresh JWKS and cleans up expired revocations.
func (m *Middleware) refreshLoop(interval time.Duration) {
	// Initial fetch
	_ = m.fetchJWKS()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			_ = m.fetchJWKS()
			m.revoked.cleanup()
		case <-m.stopCh:
			return
		}
	}
}

// legacyJWKSPath is where earlier versions looked for keys. It stays as the
// last-resort location when metadata discovery finds nothing.
const legacyJWKSPath = "/.well-known/jwks.json"

// maxAuthDocBytes bounds every document fetched from the issuer.
const maxAuthDocBytes = 1 << 20

// discoveryURLs lists where the issuer's metadata may live: the RFC 8414 form
// (well-known segment inserted before the issuer path), then the two forms
// appended to the issuer, as OpenID Connect providers publish them.
func discoveryURLs(issuer string) []string {
	issuer = strings.TrimRight(issuer, "/")
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return nil
	}
	root := u.Scheme + "://" + u.Host
	urls := []string{root + "/.well-known/oauth-authorization-server" + u.Path}
	if u.Path != "" {
		urls = append(urls, issuer+"/.well-known/oauth-authorization-server")
	}
	return append(urls, issuer+"/.well-known/openid-configuration")
}

// getLimited GETs rawURL and returns the body (at most maxAuthDocBytes).
func (m *Middleware) getLimited(rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxAuthDocBytes))
}

// discoverJWKSURL finds jwks_uri in the issuer's metadata. A document is only
// trusted when its "issuer" equals ours, which stops a look-alike metadata
// document from pointing us at someone else's keys.
func (m *Middleware) discoverJWKSURL() (string, error) {
	want := strings.TrimRight(m.config.IssuerURL, "/")
	var lastErr error
	for _, u := range discoveryURLs(m.config.IssuerURL) {
		body, err := m.getLimited(u)
		if err != nil {
			lastErr = err
			continue
		}
		var meta struct {
			Issuer  string `json:"issuer"`
			JWKSURI string `json:"jwks_uri"`
		}
		if err := json.Unmarshal(body, &meta); err != nil {
			lastErr = err
			continue
		}
		if strings.TrimRight(meta.Issuer, "/") != want {
			lastErr = fmt.Errorf("metadata at %s names issuer %q, want %q", u, meta.Issuer, want)
			continue
		}
		ju, err := url.Parse(meta.JWKSURI)
		if err != nil || (ju.Scheme != "https" && ju.Scheme != "http") || ju.Host == "" {
			lastErr = fmt.Errorf("metadata at %s has no usable jwks_uri", u)
			continue
		}
		return meta.JWKSURI, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no discovery URL")
	}
	return "", lastErr
}

// jwksLocation picks where to fetch keys from: the OAUTH_JWKS_URL override,
// else the discovered jwks_uri, else the legacy path under the issuer.
func (m *Middleware) jwksLocation() string {
	if m.config.JWKSURL != "" {
		return m.config.JWKSURL
	}
	u, err := m.discoverJWKSURL()
	if err == nil {
		return u
	}
	slog.Debug("jwks_uri discovery failed, using the legacy path", "reason", err.Error())
	return strings.TrimRight(m.config.IssuerURL, "/") + legacyJWKSPath
}

// fetchJWKS loads the signing keys and replaces the cache.
func (m *Middleware) fetchJWKS() error {
	body, err := m.getLimited(m.jwksLocation())
	if err != nil {
		return fmt.Errorf("fetch JWKS: %w", err)
	}

	var jwks jwksDocument
	if err := json.Unmarshal(body, &jwks); err != nil {
		return fmt.Errorf("parse JWKS: %w", err)
	}

	keys := make(map[string]*verifyKey)
	for _, k := range jwks.Keys {
		// "use" is optional in RFC 7517; a key meant for encryption is skipped.
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		vk, err := k.verifyKey()
		if err != nil {
			continue
		}
		keys[k.Kid] = vk
	}

	m.jwksCache.setKeys(keys)
	return nil
}

// --- JWKS types and cache ---

type jwksDocument struct {
	Keys []jwksKey `json:"keys"`
}

type jwksKey struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// Supported JWS algorithms (RFC 7518).
const (
	algRS256 = "RS256"
	algPS256 = "PS256"
	algES256 = "ES256"
)

// verifyKey is one public signing key plus the algorithm the JWKS pinned for it,
// if any. Exactly one of rsa and ec is set.
type verifyKey struct {
	rsa *rsa.PublicKey
	ec  *ecdsa.PublicKey
	alg string
}

// allows reports whether a token signed with alg may be checked against this
// key: the key type must fit the algorithm, and a pinned alg must match.
func (k *verifyKey) allows(alg string) bool {
	if k.alg != "" && k.alg != alg {
		return false
	}
	switch alg {
	case algRS256, algPS256:
		return k.rsa != nil
	case algES256:
		return k.ec != nil
	}
	return false
}

func (k *verifyKey) verify(alg string, digest, sig []byte) error {
	switch alg {
	case algRS256:
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, digest, sig)
	case algPS256:
		return rsa.VerifyPSS(k.rsa, crypto.SHA256, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	case algES256:
		// JWS ES256 signatures are the fixed-width R||S concatenation (RFC 7518 3.4).
		if len(sig) != 64 {
			return errors.New("ES256 signature must be 64 bytes")
		}
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(k.ec, digest, r, s) {
			return errors.New("ECDSA verification failed")
		}
		return nil
	}
	return fmt.Errorf("unsupported algorithm: %s", alg)
}

// verifyKey converts a JWK into a verification key, or reports why it cannot be used.
func (k jwksKey) verifyKey() (*verifyKey, error) {
	switch k.Kty {
	case "RSA":
		if k.Alg != "" && k.Alg != algRS256 && k.Alg != algPS256 {
			return nil, fmt.Errorf("unsupported alg %q for an RSA key", k.Alg)
		}
		pub, err := parseRSAPublicKey(k)
		if err != nil {
			return nil, err
		}
		return &verifyKey{rsa: pub, alg: k.Alg}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported curve %q", k.Crv)
		}
		if k.Alg != "" && k.Alg != algES256 {
			return nil, fmt.Errorf("unsupported alg %q for an EC key", k.Alg)
		}
		pub, err := parseECPublicKey(k)
		if err != nil {
			return nil, err
		}
		return &verifyKey{ec: pub, alg: k.Alg}, nil
	}
	return nil, fmt.Errorf("unsupported key type %q", k.Kty)
}

type jwksCache struct {
	mu   sync.RWMutex
	keys map[string]*verifyKey
}

func newJWKSCache() *jwksCache {
	return &jwksCache{
		keys: make(map[string]*verifyKey),
	}
}

func (c *jwksCache) getKey(kid string) (*verifyKey, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	key, ok := c.keys[kid]
	if !ok {
		return nil, fmt.Errorf("key %q not found in cache", kid)
	}
	return key, nil
}

func (c *jwksCache) setKeys(keys map[string]*verifyKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys = keys
}

// parseECPublicKey builds a P-256 public key from the JWK x and y coordinates.
// The standard library rejects a point that is not on the curve.
func parseECPublicKey(k jwksKey) (*ecdsa.PublicKey, error) {
	xb, err := base64URLDecode(k.X)
	if err != nil {
		return nil, fmt.Errorf("decode x: %w", err)
	}
	yb, err := base64URLDecode(k.Y)
	if err != nil {
		return nil, fmt.Errorf("decode y: %w", err)
	}
	if len(xb) != 32 || len(yb) != 32 {
		return nil, errors.New("P-256 coordinates must be 32 bytes")
	}
	point := append(append([]byte{0x04}, xb...), yb...) // uncompressed form
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, fmt.Errorf("invalid EC point: %w", err)
	}
	return pub, nil
}

func parseRSAPublicKey(k jwksKey) (*rsa.PublicKey, error) {
	nBytes, err := base64URLDecode(k.N)
	if err != nil {
		return nil, fmt.Errorf("decode modulus: %w", err)
	}
	eBytes, err := base64URLDecode(k.E)
	if err != nil {
		return nil, fmt.Errorf("decode exponent: %w", err)
	}

	n := new(big.Int).SetBytes(nBytes)
	e := new(big.Int).SetBytes(eBytes)

	if !e.IsInt64() {
		return nil, errors.New("exponent too large")
	}

	return &rsa.PublicKey{
		N: n,
		E: int(e.Int64()),
	}, nil
}

// --- JWT types ---

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

type jwtPayload struct {
	Iss       string   `json:"iss"`
	Sub       string   `json:"sub"`
	Aud       audience `json:"aud"`
	Exp       int64    `json:"exp"`
	Nbf       int64    `json:"nbf"`
	Iat       int64    `json:"iat"`
	Jti       string   `json:"jti"`
	TenantID  string   `json:"tenant_id"`
	SessionID string   `json:"session_id"`
	// Scope is the OAuth 2.0 space-delimited scope string (RFC 8693 / RFC 6749).
	Scope string `json:"scope"`
	// Scp is the array-form scope claim used by some IdPs (e.g. Azure AD, Okta).
	Scp scopeList `json:"scp"`
}

// scopes returns the de-duplicated union of the space-delimited "scope" claim
// and the array "scp" claim, preserving first-seen order. An empty result means
// the token carried no scope claim at all.
func (p *jwtPayload) scopes() []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, s := range strings.Fields(p.Scope) {
		add(s)
	}
	for _, s := range p.Scp {
		add(s)
	}
	return out
}

// scopeList tolerates the "scp" claim arriving as either a JSON array of
// strings or a single space-delimited string, mirroring the audience handling.
type scopeList []string

func (s *scopeList) UnmarshalJSON(data []byte) error {
	var multi []string
	if err := json.Unmarshal(data, &multi); err == nil {
		*s = scopeList(multi)
		return nil
	}

	var single string
	if err := json.Unmarshal(data, &single); err != nil {
		return err
	}
	*s = scopeList(strings.Fields(single))
	return nil
}

// audience handles the fact that "aud" can be a string or array of strings.
type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*a = audience{single}
		return nil
	}

	var multi []string
	if err := json.Unmarshal(data, &multi); err != nil {
		return err
	}
	*a = audience(multi)
	return nil
}

func (p *jwtPayload) hasAudience(expected string) bool {
	for _, a := range p.Aud {
		if a == expected {
			return true
		}
	}
	return false
}

// --- Revocation store ---

type revocationEntry struct {
	expiry time.Time
}

// revocationKeyPrefix namespaces revocation entries within a shared persist.Store
// so they cannot collide with other subsystems (e.g. rate-limit quotas).
const revocationKeyPrefix = "auth/revoked/"

// revocationStore tracks revoked JTIs. The in-memory map is always authoritative
// for the running process; an optional persist.Store (H2) adds durability across
// restarts and is consulted as an additional source of truth. A JTI is treated
// as revoked if it is present in EITHER the memory map or the backing store
// (fail-closed: a revocation is never lost because one layer missed it).
type revocationStore struct {
	mu      sync.RWMutex
	entries map[string]revocationEntry
	store   persist.Store
}

func newRevocationStore(store persist.Store) *revocationStore {
	return &revocationStore{
		entries: make(map[string]revocationEntry),
		store:   store,
	}
}

func (s *revocationStore) add(jti string, expiry time.Time) {
	s.mu.Lock()
	s.entries[jti] = revocationEntry{expiry: expiry}
	store := s.store
	s.mu.Unlock()

	if store != nil {
		// Persist with a TTL matching natural token expiry so the backing
		// store self-cleans. A non-positive TTL would store without expiry;
		// guard against already-expired inputs by skipping the write.
		ttl := time.Until(expiry)
		if ttl > 0 {
			store.Set(context.Background(), revocationKeyPrefix+jti, []byte{1}, ttl)
		}
	}
}

func (s *revocationStore) isRevoked(jti string) bool {
	s.mu.RLock()
	_, ok := s.entries[jti]
	store := s.store
	s.mu.RUnlock()

	if ok {
		return true
	}
	if store != nil {
		if _, found := store.Get(context.Background(), revocationKeyPrefix+jti); found {
			return true
		}
	}
	return false
}

func (s *revocationStore) cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for jti, entry := range s.entries {
		if now.After(entry.expiry) {
			delete(s.entries, jti)
		}
	}
	// The backing store self-expires entries via their TTL, so no explicit
	// store cleanup is required here.
}

// --- Helpers ---

func base64URLDecode(s string) ([]byte, error) {
	// Add padding if necessary
	switch len(s) % 4 {
	case 2:
		s += "=="
	case 3:
		s += "="
	}
	return base64.URLEncoding.DecodeString(s)
}

// --- Context helpers ---

// WithIdentity returns ctx with the tenant and user identity attached, using the
// same context keys the HTTP Wrap path sets. It is a convenience/consistency
// helper — a single typed entry point so non-HTTP transports (e.g. the STDIO
// single-user identity injector in main.go) set identity the same way Wrap does,
// rather than each caller open-coding two context.WithValue calls. (It is not an
// access-control boundary: the ContextKey* constants are exported.)
func WithIdentity(ctx context.Context, tenantID, userID string) context.Context {
	ctx = context.WithValue(ctx, ContextKeyTenantID, tenantID)
	return context.WithValue(ctx, ContextKeyUserID, userID)
}

func TenantIDFromContext(ctx context.Context) string {
	if v := ctx.Value(ContextKeyTenantID); v != nil {
		return v.(string)
	}
	return "default"
}

func UserIDFromContext(ctx context.Context) string {
	if v := ctx.Value(ContextKeyUserID); v != nil {
		return v.(string)
	}
	return "anonymous"
}

// ScopesFromContext returns the scopes attached to the request context by Wrap,
// or nil if none were set (no auth, or a token without a scope claim). It is
// empty-safe: a nil context value or a value of an unexpected type yields nil.
func ScopesFromContext(ctx context.Context) []string {
	if v := ctx.Value(ContextKeyScopes); v != nil {
		if scopes, ok := v.([]string); ok {
			return scopes
		}
	}
	return nil
}

// RequestIDFromContext returns the request correlation ID attached to the
// context (by the transport-layer ingress middleware), or "" if none is set.
// Empty-safe for nil values and unexpected types.
func RequestIDFromContext(ctx context.Context) string {
	if v := ctx.Value(ContextKeyRequestID); v != nil {
		if id, ok := v.(string); ok {
			return id
		}
	}
	return ""
}

// SourceIPFromContext returns the client IP attached by the HTTP ingress
// middleware (proxy-aware), or "" if none is set (e.g. STDIO transport, where
// there is no network peer). Empty-safe for nil values and unexpected types.
func SourceIPFromContext(ctx context.Context) string {
	if v := ctx.Value(ContextKeySourceIP); v != nil {
		if ip, ok := v.(string); ok {
			return ip
		}
	}
	return ""
}

// EnforceScopes decides whether a caller carrying the given token scopes may
// invoke the named tool. It centralizes the scope-gate policy so the SDK
// receiving-middleware (wired in main.go) and any future caller share one
// implementation. It returns nil to allow, or a non-nil error describing the
// missing scope to deny.
//
// Policy (permissive by default, fail-closed only on present-but-insufficient):
//   - ENFORCE_SCOPES=false              => always allow.
//   - ENFORCE_SCOPES=true, no scopes    => allow (backward-compatible: tokens
//     issued before scopes existed keep working).
//   - ENFORCE_SCOPES=true, scopes set   => require one of: the wildcard
//     "tool:*", the exact "tool:<toolName>", or the coarse-grained "research"
//     scope; AND every entry in REQUIRED_SCOPES (if configured) must be present.
//     Otherwise reject.
func (m *Middleware) EnforceScopes(scopes []string, toolName string) error {
	missing, needTool := m.scopeShortfall(scopes, toolName)
	if len(missing) > 0 {
		return fmt.Errorf("missing required scope %q", missing[0])
	}
	if needTool {
		return fmt.Errorf("insufficient scope for tool %q: require one of tool:*, tool:%s, or research", toolName, toolName)
	}
	return nil
}

// scopeShortfall is the single implementation of the scope policy above. It
// returns the REQUIRED_SCOPES entries the token lacks and whether the token has
// no scope that covers the tool. Both are empty/false when the call is allowed.
func (m *Middleware) scopeShortfall(scopes []string, toolName string) (missing []string, needTool bool) {
	if !m.config.EnforceScopes {
		return nil, false
	}
	if len(scopes) == 0 {
		// Token carried no scope claim: permissive, backward-compatible.
		return nil, false
	}

	have := make(map[string]struct{}, len(scopes))
	for _, s := range scopes {
		have[s] = struct{}{}
	}
	for _, req := range m.config.RequiredScopes {
		if _, ok := have[req]; !ok {
			missing = append(missing, req)
		}
	}
	for _, ok := range []string{"tool:*", "tool:" + toolName, "research"} {
		if _, has := have[ok]; has {
			return missing, false
		}
	}
	return missing, true
}

// scopesNeeded lists the scopes to ask for in an insufficient_scope challenge:
// every missing required scope, plus the coarse "research" scope when nothing
// covers the tool. Empty means the call is allowed.
func (m *Middleware) scopesNeeded(scopes []string, toolName string) []string {
	missing, needTool := m.scopeShortfall(scopes, toolName)
	if needTool {
		missing = append(missing, "research")
	}
	return missing
}
