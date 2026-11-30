//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const oauthResourceURL = "https://mcp.example.test/mcp"

func (h *httpHarness) get(path string) (int, http.Header, string) {
	h.t.Helper()
	req, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet, h.baseURL+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}

// Protected resource metadata is public (no token) and names the issuer.
func TestOAuth_ProtectedResourceMetadata(t *testing.T) {
	h, _, issuer := newOAuthHarness(t, "OAUTH_RESOURCE_URL="+oauthResourceURL, "REQUIRED_SCOPES=research")
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		status, hdr, body := h.get(path)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d, want 200 with no token: %s", path, status, body)
		}
		if ct := hdr.Get("Content-Type"); ct != "application/json" {
			t.Errorf("GET %s: Content-Type %q", path, ct)
		}
		var doc struct {
			Resource string   `json:"resource"`
			Servers  []string `json:"authorization_servers"`
			Scopes   []string `json:"scopes_supported"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("GET %s: %v\n%s", path, err, body)
		}
		if doc.Resource != oauthResourceURL || len(doc.Servers) != 1 || doc.Servers[0] != issuer {
			t.Errorf("GET %s: got %+v, want resource %s and server %s", path, doc, oauthResourceURL, issuer)
		}
		if len(doc.Scopes) != 1 || doc.Scopes[0] != "research" {
			t.Errorf("GET %s: scopes_supported = %v", path, doc.Scopes)
		}
	}
	if status, _, _ := h.get("/.well-known/oauth-authorization-server"); status != http.StatusNotFound {
		t.Errorf("fake authorization server metadata is still served (status %d)", status)
	}
}

// A 401 tells the client where to find the metadata and what scope to ask for.
func TestOAuth_ChallengeOn401(t *testing.T) {
	h, _, _ := newOAuthHarness(t, "OAUTH_RESOURCE_URL="+oauthResourceURL, "REQUIRED_SCOPES=research")

	resp := h.initBare()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	got := resp.Header.Get("WWW-Authenticate")
	for _, want := range []string{
		`resource_metadata="https://mcp.example.test/.well-known/oauth-protected-resource/mcp"`,
		`scope="research"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WWW-Authenticate %q is missing %s", got, want)
		}
	}
	if strings.Contains(got, "error=") {
		t.Errorf("no credentials were sent, so no error code is allowed: %q", got)
	}
}

// A bad token gets error="invalid_token" and a body that leaks no detail.
func TestOAuth_InvalidTokenChallengeLeaksNothing(t *testing.T) {
	h, _, issuer := newOAuthHarness(t, "OAUTH_RESOURCE_URL="+oauthResourceURL)
	h.bearer("not.a.realjwt")
	resp := h.initBare()
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("WWW-Authenticate"); !strings.Contains(got, `error="invalid_token"`) {
		t.Errorf("WWW-Authenticate = %q, want error=\"invalid_token\"", got)
	}
	for _, leak := range []string{issuer, oauthAudience, "malformed"} {
		if strings.Contains(string(body), leak) {
			t.Errorf("401 body leaks %q: %s", leak, body)
		}
	}
}

// A 2026-07-28 client names the tool in Mcp-Name, so the scope check happens
// before the request is processed and answers 403 insufficient_scope.
func TestOAuth_InsufficientScopeIs403OverHTTP(t *testing.T) {
	h, key, issuer := newOAuthHarness(t, "ENFORCE_SCOPES=true", "OAUTH_RESOURCE_URL="+oauthResourceURL)
	h.bearer(signRS256(t, key, oauthClaims(issuer, "tool:scrape_page")))

	resp, _ := h.post2026Raw("tools/call", "web_search", map[string]any{
		"name": "web_search", "arguments": map[string]any{"query": "x"},
	}, nil)
	if resp.Status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.Status)
	}
	got := resp.Header.Get("WWW-Authenticate")
	for _, want := range []string{`error="insufficient_scope"`, `scope="research"`, "resource_metadata="} {
		if !strings.Contains(got, want) {
			t.Errorf("WWW-Authenticate %q is missing %s", got, want)
		}
	}

	// The same token may call the tool it is scoped for.
	resp, raw := h.post2026Raw("tools/call", "scrape_page", map[string]any{
		"name": "scrape_page", "arguments": map[string]any{},
	}, nil)
	if resp.Status == http.StatusForbidden || resp.Status == http.StatusUnauthorized {
		t.Errorf("scoped tool: status %d (%s), want it to pass the scope check", resp.Status, raw)
	}
}

// OAUTH_ISSUER_URL without OAUTH_AUDIENCE can never validate a token, so the
// server must refuse to start and say why.
func TestOAuth_AudienceRequiredAtStartup(t *testing.T) {
	bin := buildBinary(t)
	cmd := exec.CommandContext(t.Context(), bin)
	cmd.Env = append(os.Environ(),
		"CHROME_PATH=disabled", "PORT=0", "OAUTH_ISSUER_URL=https://auth.example.test", "OAUTH_AUDIENCE=",
		"CACHE_ISOLATION=tenant", "PORT=18999")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("server started without OAUTH_AUDIENCE; want a startup error")
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("server did not exit; it should refuse to start without OAUTH_AUDIENCE")
	}
	if !strings.Contains(stderr.String(), "OAUTH_AUDIENCE") {
		t.Errorf("startup error does not name OAUTH_AUDIENCE:\n%s", stderr.String())
	}
}
