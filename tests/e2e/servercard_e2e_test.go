//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
)

// The Server Card is public and describes the running server. It is served
// even with OAuth on and no token, and it agrees with server/discover.
func TestHTTP_ServerCardIsPublicAndConsistent(t *testing.T) {
	h, _, _ := newOAuthHarness(t, "PUBLIC_URL=https://mcp.example.test/mcp")

	status, hdr, body := h.get("/mcp/server-card")
	if status != http.StatusOK {
		t.Fatalf("GET /mcp/server-card without a token: status %d: %s", status, body)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/mcp-server-card+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if hdr.Get("Access-Control-Allow-Origin") != "*" || hdr.Get("ETag") == "" {
		t.Errorf("missing CORS or ETag headers: %v", hdr)
	}
	var card struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Remotes []struct {
			Type     string   `json:"type"`
			URL      string   `json:"url"`
			Versions []string `json:"supportedProtocolVersions"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal([]byte(body), &card); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
	if card.Name == "" || card.Version == "" || len(card.Remotes) != 1 ||
		card.Remotes[0].Type != "streamable-http" || card.Remotes[0].URL != "https://mcp.example.test/mcp" {
		t.Errorf("card = %+v", card)
	}
	found := false
	for _, v := range card.Remotes[0].Versions {
		found = found || v == protocol2026
	}
	if !found {
		t.Errorf("card remote does not list %s: %v", protocol2026, card.Remotes[0].Versions)
	}

	// The MCP endpoint itself is still protected.
	resp := h.initBare()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST /mcp/ without a token: status %d, want 401", resp.StatusCode)
	}
}
