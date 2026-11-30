package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

func cardServer(t *testing.T, publicURL string, oauth bool) *httptest.Server {
	t.Helper()
	return newRealHandler(t, func(c *HTTPConfig) {
		c.PublicURL = publicURL
		if oauth {
			c.Auth = auth.NewMiddleware(config.OAuthConfig{IssuerURL: "https://issuer.invalid", Audience: "https://mcp.example/mcp"})
		}
	})
}

func fetchCard(t *testing.T, ts *httptest.Server, method string, hdr map[string]string) (reply, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, ts.URL+"/mcp/server-card", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{Status: resp.StatusCode, Header: resp.Header, Body: string(body)}, body
}

func TestServerCardContent(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "https://mcp.example/mcp/", false)
	resp, body := fetchCard(t, ts, http.MethodGet, nil)

	if resp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/mcp-server-card+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", cc)
	}
	if resp.Header.Get("ETag") == "" {
		t.Error("missing ETag")
	}
	for h, want := range map[string]string{
		"Access-Control-Allow-Origin":   "*",
		"Access-Control-Allow-Methods":  "GET",
		"Access-Control-Allow-Headers":  "Content-Type, If-None-Match",
		"Access-Control-Expose-Headers": "ETag",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}

	var card map[string]any
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
	// Required by the schema: $schema, description, name, version.
	for _, k := range []string{"$schema", "description", "name", "version"} {
		if v, _ := card[k].(string); v == "" {
			t.Errorf("required field %q is empty or missing", k)
		}
	}
	if !regexp.MustCompile(`^[A-Za-z0-9.-]+/[A-Za-z0-9._-]+$`).MatchString(card["name"].(string)) {
		t.Errorf("name %q is not reverse-DNS with exactly one slash", card["name"])
	}
	if card["$schema"] != "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json" {
		t.Errorf("$schema = %v", card["$schema"])
	}
	if card["version"] != "test" {
		t.Errorf("version = %v, want the server version", card["version"])
	}
	remotes, _ := card["remotes"].([]any)
	if len(remotes) != 1 {
		t.Fatalf("remotes = %v, want one", card["remotes"])
	}
	r := remotes[0].(map[string]any)
	if r["type"] != "streamable-http" || r["url"] != "https://mcp.example/mcp" {
		t.Errorf("remote = %v, want streamable-http at https://mcp.example/mcp (trailing slash trimmed)", r)
	}
}

func TestServerCardHasNoRemoteWithoutAUsableURL(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"", "mcp-server", "ftp://mcp.example/mcp", "https://"} {
		_, body := fetchCard(t, cardServer(t, u, false), http.MethodGet, nil)
		if strings.Contains(string(body), `"remotes"`) {
			t.Errorf("PublicURL %q: card has remotes: %s", u, body)
		}
	}
}

func TestServerCardRevalidation(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "https://mcp.example/mcp", false)
	resp, _ := fetchCard(t, ts, http.MethodGet, nil)
	etag := resp.Header.Get("ETag")

	for name, header := range map[string]string{
		"exact":         etag,
		"weak":          "W/" + etag,
		"in a list":     `"other", ` + etag,
		"star":          "*",
		"exact, spaces": "  " + etag + "  ",
	} {
		r, body := fetchCard(t, ts, http.MethodGet, map[string]string{"If-None-Match": header})
		if r.Status != http.StatusNotModified || len(body) != 0 {
			t.Errorf("%s: status %d with %d body bytes, want 304 and none", name, r.Status, len(body))
		}
	}
	if r, _ := fetchCard(t, ts, http.MethodGet, map[string]string{"If-None-Match": `"stale"`}); r.Status != http.StatusOK {
		t.Errorf("a stale ETag must get the card, status %d", r.Status)
	}
}

// The card is public: no token, any Origin, even with OAuth on and strict CORS.
func TestServerCardIsPublic(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "https://mcp.example/mcp", true)
	for name, hdr := range map[string]map[string]string{
		"no credentials":   nil,
		"foreign origin":   {"Origin": "https://evil.example"},
		"HEAD is fine too": nil,
	} {
		method := http.MethodGet
		if strings.HasPrefix(name, "HEAD") {
			method = http.MethodHead
		}
		if r, _ := fetchCard(t, ts, method, hdr); r.Status != http.StatusOK {
			t.Errorf("%s: status %d, want 200", name, r.Status)
		}
	}
	// The MCP endpoint next to it is still protected.
	if got := postMCP(t, ts, "/mcp", nil); got.Status != http.StatusUnauthorized {
		t.Errorf("POST /mcp without a token: status %d, want 401", got.Status)
	}
}

// Browsers preflight a GET that sends If-None-Match. The generic CORS handler
// would answer with no allow headers for an unlisted origin; the card path
// answers for itself.
func TestServerCardPreflight(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "", false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodOptions, ts.URL+"/mcp/server-card", nil)
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "if-none-match")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), "If-None-Match") {
		t.Errorf("preflight headers = %v", resp.Header)
	}
}

// Only GET, HEAD and OPTIONS serve the card. Any other method on that path falls
// through to the MCP endpoint (the "/mcp/" subtree), which refuses it; it never
// returns the card.
func TestServerCardOnlyServedForGetAndHead(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "", false)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		r, body := fetchCard(t, ts, m, nil)
		if r.Status == http.StatusOK || strings.Contains(string(body), serverCardSchema) {
			t.Errorf("%s returned the card (status %d)", m, r.Status)
		}
	}
}

// The card is read before connecting, so it must not contradict server/discover
// (version, supported protocol versions) and must match the registry entry.
func TestServerCardAgreesWithDiscover(t *testing.T) {
	t.Parallel()
	ts := cardServer(t, "https://mcp.example/mcp", false)
	_, body := fetchCard(t, ts, http.MethodGet, nil)
	var card struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Desc    string `json:"description"`
		Remotes []struct {
			Versions []string `json:"supportedProtocolVersions"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatal(err)
	}

	disc := mcp2026(t, ts, "server/discover", "", nil)
	var discVersions []string
	for _, v := range disc["supportedVersions"].([]any) {
		discVersions = append(discVersions, v.(string))
	}
	if !reflect.DeepEqual(card.Remotes[0].Versions, discVersions) {
		t.Errorf("card supports %v, discover supports %v", card.Remotes[0].Versions, discVersions)
	}
	info := disc["_meta"].(map[string]any)["io.modelcontextprotocol/serverInfo"].(map[string]any)
	if info["version"] != card.Version {
		t.Errorf("serverInfo.version %v != card version %s", info["version"], card.Version)
	}
	if !strings.HasSuffix(card.Name, "/"+info["name"].(string)) {
		t.Errorf("card name %q should end with the runtime serverInfo.name %q", card.Name, info["name"])
	}

	// The registry entry (server.json) describes the same server.
	raw, err := os.ReadFile("../../server.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Title       string `json:"title"`
	}
	if err := json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Name != card.Name || reg.Description != card.Desc {
		t.Errorf("server.json (%q, %q) and the card (%q, %q) must agree", reg.Name, reg.Description, card.Name, card.Desc)
	}
	if reg.Title != serverCardTitle {
		t.Errorf("server.json title %q != card title %q", reg.Title, serverCardTitle)
	}
}
