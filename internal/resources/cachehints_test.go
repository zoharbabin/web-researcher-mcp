package resources

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReadResourceHints(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri   string
		ttl   int
		scope string
	}{
		{"lenses://catalog", StaticTTLMs, "public"},
		{"stats://tools", 0, "private"},
		{"stats://sessions", 0, "private"},
		{"stats://rate-limits", 0, "private"},
		{"stats://providers", 0, "private"},
		{"diagnostics://errors/recent", 0, "private"},
		{"diagnostics://health", 0, "private"},
		{"diagnostics://panel/spend", 0, "private"},
		{ArtifactURIPrefix + "abc123", artifactTTLMs, "private"},
		{"unknown://thing", 0, "private"}, // unknown URIs fail safe
	}
	for _, tc := range cases {
		ttl, scope := readResourceHints(tc.uri)
		if ttl != tc.ttl || scope != tc.scope {
			t.Errorf("%s: got %d/%s, want %d/%s", tc.uri, ttl, scope, tc.ttl, tc.scope)
		}
	}
}

func TestCacheHintsListAndDiscoverAreStaticPublic(t *testing.T) {
	t.Parallel()
	// A list request carries no ReadResourceParams, so it takes the static path.
	var c mcp.Cacheable
	CacheHints(context.Background(), &mcp.ListToolsRequest{Params: &mcp.ListToolsParams{}}, &c)
	if c.TTLMs != StaticTTLMs || c.CacheScope != "public" {
		t.Errorf("got %d/%s, want %d/public", c.TTLMs, c.CacheScope, StaticTTLMs)
	}
}

func TestCacheHintsReadUsesTheURI(t *testing.T) {
	t.Parallel()
	var c mcp.Cacheable
	CacheHints(context.Background(), &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: "stats://tools"}}, &c)
	if c.TTLMs != 0 || c.CacheScope != "private" {
		t.Errorf("got %d/%s, want 0/private", c.TTLMs, c.CacheScope)
	}
}
