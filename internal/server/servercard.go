package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP Server Card (SEP-2127, extension io.modelcontextprotocol/server-card, Beta).
// A small public JSON document that tells a client what this server is and where
// to connect, before it connects. It lists no tools: those come from tools/list.
//
// Served at GET <mcp endpoint>/server-card, the location the extension reserves.
// The card is static and public by design, so it carries no tenant data, no
// secrets and no internal addresses. It must agree with server/discover
// (version, supported protocol versions); TestServerCardAgreesWithDiscover pins that.

const (
	serverCardPath      = "/mcp/server-card"
	serverCardMediaType = "application/mcp-server-card+json"
	serverCardSchema    = "https://static.modelcontextprotocol.io/schemas/v1/server-card.schema.json"

	// serverCardName is the reverse-DNS name the extension requires (exactly one
	// slash). It matches the registry name in server.json. The part after the
	// slash is the runtime serverInfo.name.
	serverCardName        = "io.github.zoharbabin/web-researcher-mcp"
	serverCardTitle       = "Web Researcher MCP"
	serverCardDescription = "Search the web and primary sources, read pages behind your logins, verify citations. Runs locally."
	serverCardWebsite     = "https://github.com/zoharbabin/web-researcher-mcp"
)

type serverCard struct {
	Schema      string           `json:"$schema"`
	Name        string           `json:"name"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Version     string           `json:"version"`
	WebsiteURL  string           `json:"websiteUrl"`
	Repository  serverCardRepo   `json:"repository"`
	Remotes     []serverCardRemo `json:"remotes,omitempty"`
}

type serverCardRepo struct {
	URL    string `json:"url"`
	Source string `json:"source"`
}

type serverCardRemo struct {
	Type                      string   `json:"type"`
	URL                       string   `json:"url"`
	SupportedProtocolVersions []string `json:"supportedProtocolVersions"`
}

// buildServerCard assembles the card. publicURL is the canonical public URL of
// the MCP endpoint; without a usable one the card has no remotes, because a
// remote needs an absolute URL a client can reach.
func buildServerCard(version, publicURL string) serverCard {
	card := serverCard{
		Schema:      serverCardSchema,
		Name:        serverCardName,
		Title:       serverCardTitle,
		Description: serverCardDescription,
		Version:     version,
		WebsiteURL:  serverCardWebsite,
		Repository:  serverCardRepo{URL: serverCardWebsite, Source: "github"},
	}
	if u, err := url.Parse(publicURL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		card.Remotes = []serverCardRemo{{
			Type:                      "streamable-http",
			URL:                       strings.TrimRight(publicURL, "/"),
			SupportedProtocolVersions: mcp.SupportedProtocolVersions(),
		}}
	}
	return card
}

// serverCardCORS are the headers browser clients need to read the card. The
// card is public, so any origin may read it.
func serverCardCORS(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET")
	h.Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
	h.Set("Access-Control-Expose-Headers", "ETag")
}

// serverCardHandler serves the card with an ETag so clients can revalidate.
func serverCardHandler(version, publicURL string) http.Handler {
	body, _ := json.Marshal(buildServerCard(version, publicURL)) // fixed shape of strings: cannot fail
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		serverCardCORS(h)
		h.Set("Content-Type", serverCardMediaType)
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("ETag", etag)
		if match := r.Header.Get("If-None-Match"); match != "" && etagMatches(match, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(body)
	})
}

// etagMatches reports whether an If-None-Match value names etag (or is "*").
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}

// serverCardPreflight answers the CORS preflight for the card.
func serverCardPreflight() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		serverCardCORS(w.Header())
		w.Header().Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
	})
}
