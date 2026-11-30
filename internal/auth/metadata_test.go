package auth

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

// metaMiddleware builds a Middleware with a custom OAuth config. The issuer is
// the JWKS test server, so tokens signed by key validate.
func metaMiddleware(t *testing.T, key *rsa.PrivateKey, mutate func(*config.OAuthConfig)) (*Middleware, string) {
	t.Helper()
	jwksSrv := httptest.NewServer(jwksHandler(t, "key-1", &key.PublicKey))
	t.Cleanup(jwksSrv.Close)
	cfg := config.OAuthConfig{
		IssuerURL:           jwksSrv.URL,
		Audience:            "mcp-server",
		JWKSRefreshInterval: time.Hour,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	m := NewMiddleware(cfg)
	t.Cleanup(m.Stop)
	if err := m.fetchJWKS(); err != nil {
		t.Fatalf("initial JWKS fetch: %v", err)
	}
	return m, jwksSrv.URL
}

func TestMetadataPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  config.OAuthConfig
		want []string
	}{
		{"no issuer publishes nothing", config.OAuthConfig{}, nil},
		{"audience is a URL with a path", config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "https://mcp.example/mcp"},
			[]string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"}},
		{"resource URL wins over audience", config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "x", ResourceURL: "https://mcp.example/api/v1/"},
			[]string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/api/v1"}},
		{"audience that is not a URL falls back to /mcp", config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "mcp-server"},
			[]string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"}},
	}
	for _, tc := range cases {
		m := &Middleware{config: tc.cfg}
		if got := m.MetadataPaths(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: paths = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResourceMetadataURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		resource string
		want     string
	}{
		{"https://mcp.example/mcp", "https://mcp.example/.well-known/oauth-protected-resource/mcp"},
		{"https://mcp.example/mcp/", "https://mcp.example/.well-known/oauth-protected-resource/mcp"},
		{"https://mcp.example", "https://mcp.example/.well-known/oauth-protected-resource"},
		{"http://localhost:3000/mcp", "http://localhost:3000/.well-known/oauth-protected-resource/mcp"},
		{"mcp-server", ""},
		{"ftp://mcp.example/mcp", ""},
		{"", ""},
	}
	for _, tc := range cases {
		m := &Middleware{config: config.OAuthConfig{IssuerURL: "https://auth.example", ResourceURL: tc.resource}}
		if got := m.resourceMetadataURL(); got != tc.want {
			t.Errorf("resource %q: got %q, want %q", tc.resource, got, tc.want)
		}
	}
}

func TestMetadataHandlerDocument(t *testing.T) {
	t.Parallel()
	m := &Middleware{config: config.OAuthConfig{
		IssuerURL:      "https://auth.example",
		Audience:       "https://mcp.example/mcp",
		RequiredScopes: []string{"research"},
	}}
	rec := httptest.NewRecorder()
	m.MetadataHandler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/.well-known/oauth-protected-resource", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if doc["resource"] != "https://mcp.example/mcp" {
		t.Errorf("resource = %v", doc["resource"])
	}
	if !reflect.DeepEqual(doc["authorization_servers"], []any{"https://auth.example"}) {
		t.Errorf("authorization_servers = %v", doc["authorization_servers"])
	}
	if !reflect.DeepEqual(doc["scopes_supported"], []any{"research"}) {
		t.Errorf("scopes_supported = %v", doc["scopes_supported"])
	}
	if !reflect.DeepEqual(doc["bearer_methods_supported"], []any{"header"}) {
		t.Errorf("bearer_methods_supported = %v", doc["bearer_methods_supported"])
	}
	if strings.Contains(rec.Body.String(), "offline_access") {
		t.Error("metadata must not list offline_access")
	}
}

func TestMetadataHandlerOmitsEmptyScopes(t *testing.T) {
	t.Parallel()
	m := &Middleware{config: config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "https://mcp.example/mcp"}}
	rec := httptest.NewRecorder()
	m.MetadataHandler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if strings.Contains(rec.Body.String(), "scopes_supported") {
		t.Errorf("scopes_supported should be omitted when no scopes are configured: %s", rec.Body.String())
	}
}

func TestChallengeFormat(t *testing.T) {
	t.Parallel()
	m := &Middleware{config: config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "https://mcp.example/mcp"}}
	const prm = `resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`
	cases := []struct {
		errCode string
		scopes  []string
		want    string
	}{
		{"", nil, "Bearer " + prm},
		{"", []string{"research"}, "Bearer " + prm + `, scope="research"`},
		{"invalid_token", nil, "Bearer " + prm + `, error="invalid_token"`},
		{"insufficient_scope", []string{"a", "b"}, "Bearer " + prm + `, error="insufficient_scope", scope="a b"`},
		{"", []string{`ev"il\`}, "Bearer " + prm + `, scope="evil"`}, // quotes and backslashes stripped
	}
	for _, tc := range cases {
		if got := m.challenge(tc.errCode, tc.scopes); got != tc.want {
			t.Errorf("challenge(%q,%v):\n got %s\nwant %s", tc.errCode, tc.scopes, got, tc.want)
		}
	}
	bare := &Middleware{config: config.OAuthConfig{IssuerURL: "https://auth.example", Audience: "mcp-server"}}
	if got := bare.challenge("", nil); got != "Bearer" {
		t.Errorf("no resource URL and no scope: got %q, want plain Bearer", got)
	}
}

func serve(t *testing.T, m *Middleware, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	called := false
	h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/mcp", nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK && !called {
		t.Error("200 without reaching the handler")
	}
	return rec
}

func TestMissingCredentialsChallenge(t *testing.T) {
	t.Parallel()
	key := testKey(t)
	m, _ := metaMiddleware(t, key, func(c *config.OAuthConfig) {
		c.Audience = "https://mcp.example/mcp"
		c.RequiredScopes = []string{"research"}
	})
	for name, hdr := range map[string]map[string]string{
		"no Authorization header": nil,
		"basic scheme":            {"Authorization": "Basic Zm9vOmJhcg=="},
	} {
		rec := serve(t, m, hdr)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, rec.Code)
		}
		got := rec.Header().Get("WWW-Authenticate")
		if !strings.Contains(got, `resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`) ||
			!strings.Contains(got, `scope="research"`) {
			t.Errorf("%s: WWW-Authenticate = %q", name, got)
		}
		if strings.Contains(got, "error=") {
			t.Errorf("%s: RFC 6750 says no error code when credentials are absent: %q", name, got)
		}
		if strings.TrimSpace(rec.Body.String()) != "Unauthorized" {
			t.Errorf("%s: body = %q, want generic", name, rec.Body.String())
		}
	}
}

func scopedToken(t *testing.T, key *rsa.PrivateKey, issuer, aud, scope string) string {
	t.Helper()
	p := validPayload(issuer)
	p["aud"] = aud
	if scope != "" {
		p["scope"] = scope
	}
	return signJWT(t, key, "key-1", p)
}

func TestInsufficientScopeIs403WithChallenge(t *testing.T) {
	t.Parallel()
	key := testKey(t)
	m, issuer := metaMiddleware(t, key, func(c *config.OAuthConfig) {
		c.Audience = "https://mcp.example/mcp"
		c.EnforceScopes = true
	})

	call := func(scope string, hdr map[string]string) *httptest.ResponseRecorder {
		h := map[string]string{"Authorization": "Bearer " + scopedToken(t, key, issuer, "https://mcp.example/mcp", scope)}
		for k, v := range hdr {
			h[k] = v
		}
		return serve(t, m, h)
	}
	toolCall := map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "web_search"}

	// Token scoped to something unrelated: 403 asking for "research".
	rec := call("unrelated", toolCall)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	got := rec.Header().Get("WWW-Authenticate")
	for _, want := range []string{`error="insufficient_scope"`, `scope="research"`, `resource_metadata="https://mcp.example/.well-known/oauth-protected-resource/mcp"`} {
		if !strings.Contains(got, want) {
			t.Errorf("WWW-Authenticate %q is missing %s", got, want)
		}
	}

	// Allowed: coarse scope, exact tool scope, wildcard, no scope claim at all.
	for _, scope := range []string{"research", "tool:web_search", "tool:*", ""} {
		if rec := call(scope, toolCall); rec.Code != http.StatusOK {
			t.Errorf("scope %q: status = %d, want 200", scope, rec.Code)
		}
	}

	// Other methods and clients with no Mcp-Name header pass this layer. The
	// tools/call gate in main.go remains the backstop for those.
	if rec := call("unrelated", map[string]string{"Mcp-Method": "tools/list"}); rec.Code != http.StatusOK {
		t.Errorf("tools/list: status = %d, want 200", rec.Code)
	}
	if rec := call("unrelated", nil); rec.Code != http.StatusOK {
		t.Errorf("legacy client without Mcp-Name: status = %d, want 200", rec.Code)
	}
}

func TestInsufficientScopeListsMissingRequiredScopes(t *testing.T) {
	t.Parallel()
	key := testKey(t)
	m, issuer := metaMiddleware(t, key, func(c *config.OAuthConfig) {
		c.EnforceScopes = true
		c.RequiredScopes = []string{"kaltura:read", "audit"}
	})
	rec := serve(t, m, map[string]string{
		"Authorization": "Bearer " + scopedToken(t, key, issuer, "mcp-server", "research kaltura:read"),
		"Mcp-Method":    "tools/call", "Mcp-Name": "web_search",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, `scope="audit"`) {
		t.Errorf("challenge should ask only for the missing scope: %q", got)
	}
}

func TestScopeEnforcementOffNeverReturns403(t *testing.T) {
	t.Parallel()
	key := testKey(t)
	m, issuer := metaMiddleware(t, key, nil) // EnforceScopes false
	rec := serve(t, m, map[string]string{
		"Authorization": "Bearer " + scopedToken(t, key, issuer, "mcp-server", "unrelated"),
		"Mcp-Method":    "tools/call", "Mcp-Name": "web_search",
	})
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 when ENFORCE_SCOPES is off", rec.Code)
	}
}

// EnforceScopes (the tools/call backstop) must agree with the HTTP-layer check.
func TestEnforceScopesAgreesWithScopesNeeded(t *testing.T) {
	t.Parallel()
	m := &Middleware{config: config.OAuthConfig{EnforceScopes: true, RequiredScopes: []string{"audit"}}}
	cases := []struct {
		scopes []string
		tool   string
	}{
		{nil, "web_search"},
		{[]string{"research", "audit"}, "web_search"},
		{[]string{"research"}, "web_search"},
		{[]string{"tool:web_search", "audit"}, "web_search"},
		{[]string{"tool:other", "audit"}, "web_search"},
		{[]string{"tool:*"}, "web_search"},
	}
	for _, tc := range cases {
		denied := m.EnforceScopes(tc.scopes, tc.tool) != nil
		needed := len(m.scopesNeeded(tc.scopes, tc.tool)) > 0
		if denied != needed {
			t.Errorf("scopes %v tool %s: EnforceScopes denied=%v but scopesNeeded=%v", tc.scopes, tc.tool, denied, m.scopesNeeded(tc.scopes, tc.tool))
		}
	}
}
