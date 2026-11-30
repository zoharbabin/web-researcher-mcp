package auth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// Protected resource metadata (RFC 9728) and WWW-Authenticate challenges, as
// required of an MCP server by the 2026-07-28 authorization spec. This server is
// a resource server only: it names the authorization server that issues its
// tokens and never issues tokens itself.

const prmWellKnown = "/.well-known/oauth-protected-resource"

// metadataEnabled reports whether OAuth is configured. Without an issuer the
// server runs unauthenticated and publishes no metadata.
func (m *Middleware) metadataEnabled() bool { return m.config.IssuerURL != "" }

// resourceURL is the canonical MCP endpoint URL: OAUTH_RESOURCE_URL, else the
// audience tokens must carry.
func (m *Middleware) resourceURL() string {
	if m.config.ResourceURL != "" {
		return m.config.ResourceURL
	}
	return m.config.Audience
}

// parsedResource returns the resource URL when it is an absolute http(s) URL.
func (m *Middleware) parsedResource() (*url.URL, bool) {
	u, err := url.Parse(m.resourceURL())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, false
	}
	return u, true
}

// resourceMetadataURL is the absolute URL clients use to fetch the metadata
// document, in the RFC 9728 form that inserts the well-known segment before the
// resource path. It is "" when the resource is not an absolute URL; the
// well-known document is still served and clients may probe it directly.
func (m *Middleware) resourceMetadataURL() string {
	u, ok := m.parsedResource()
	if !ok {
		return ""
	}
	return u.Scheme + "://" + u.Host + prmWellKnown + strings.TrimRight(u.Path, "/")
}

// MetadataPaths lists the routes that serve the protected resource metadata:
// the root form and the path-suffixed form for the MCP endpoint. Empty when
// OAuth is not configured.
func (m *Middleware) MetadataPaths() []string {
	if !m.metadataEnabled() {
		return nil
	}
	suffix := "/mcp"
	if u, ok := m.parsedResource(); ok && strings.Trim(u.Path, "/") != "" {
		suffix = "/" + strings.Trim(u.Path, "/")
	}
	paths := []string{prmWellKnown}
	if suffix != "" {
		paths = append(paths, prmWellKnown+suffix)
	}
	return paths
}

type protectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// MetadataHandler serves the RFC 9728 document. It is public: it carries no
// secrets and clients need it before they hold a token.
func (m *Middleware) MetadataHandler() http.Handler {
	doc := protectedResourceMetadata{
		Resource:               m.resourceURL(),
		AuthorizationServers:   []string{m.config.IssuerURL},
		ScopesSupported:        m.config.RequiredScopes,
		BearerMethodsSupported: []string{"header"},
	}
	body, _ := json.Marshal(doc) // fixed shape of strings: cannot fail
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("Access-Control-Allow-Origin", "*") // public metadata; browser clients read it cross-origin
		_, _ = w.Write(body)
	})
}

// challenge builds a WWW-Authenticate value (RFC 6750 section 3, with the RFC
// 9728 resource_metadata parameter). errCode is "" when the request carried no
// credentials, because RFC 6750 says not to send an error code then.
func (m *Middleware) challenge(errCode string, scopes []string) string {
	var attrs []string
	if u := m.resourceMetadataURL(); u != "" {
		attrs = append(attrs, `resource_metadata="`+quoteValue(u)+`"`)
	}
	if errCode != "" {
		attrs = append(attrs, `error="`+errCode+`"`)
	}
	if len(scopes) > 0 {
		attrs = append(attrs, `scope="`+quoteValue(strings.Join(scopes, " "))+`"`)
	}
	if len(attrs) == 0 {
		return "Bearer"
	}
	return "Bearer " + strings.Join(attrs, ", ")
}

// quoteValue makes s safe inside a quoted-string: no quotes, backslashes or
// control characters.
func quoteValue(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// reject writes a 401 or 403 with a spec-shaped challenge and a generic body.
// The detail of why a token failed goes to the audit log, never to the client.
func (m *Middleware) reject(w http.ResponseWriter, status int, errCode string, scopes []string) {
	w.Header().Set("WWW-Authenticate", m.challenge(errCode, scopes))
	http.Error(w, http.StatusText(status), status)
}
