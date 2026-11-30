package resources

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Cache hints (MCP 2026-07-28, SEP-2549). Every server/discover, list and
// resources/read result carries ttlMs and cacheScope. Our lists are fixed for
// the life of the process, so they get a moderate TTL; five minutes is short
// enough that a rolling deploy is picked up quickly.
const (
	// StaticTTLMs is the freshness hint for discover and the four list methods.
	StaticTTLMs = 5 * 60 * 1000

	// ArtifactURIPrefix is the namespace of linked large payloads. internal/tools
	// registers the resource template under it.
	ArtifactURIPrefix = "research://artifact/"

	// artifactTTLMs: artifacts are content-addressed (the bytes behind an id
	// never change) but expire server-side after 30 minutes, so only a short
	// client cache is useful.
	artifactTTLMs = 60 * 1000
)

// CacheHints is the server's mcp.ServerOptions.SetCacheable hook. It must not
// call back into the server (the SDK holds a lock for list methods).
//
//   - Discover and list results: public, because the tool, prompt and resource
//     sets do not vary by caller.
//   - resources/read: chosen per URI. lenses://catalog is static and public.
//     stats:// and diagnostics:// reflect live, possibly per-tenant, operator
//     data: never cached, private. Artifacts are private (they hold one
//     caller's results) with a short TTL. Any other URI defaults to private
//     and uncached, the safe choice.
//
// A single list request always gets one scope for every page.
func CacheHints(_ context.Context, req mcp.Request, c *mcp.Cacheable) {
	if p, ok := req.GetParams().(*mcp.ReadResourceParams); ok {
		c.TTLMs, c.CacheScope = readResourceHints(p.URI)
		return
	}
	c.TTLMs = StaticTTLMs
	c.CacheScope = "public"
}

func readResourceHints(uri string) (ttlMs int, scope string) {
	switch {
	case uri == "lenses://catalog":
		return StaticTTLMs, "public"
	case strings.HasPrefix(uri, ArtifactURIPrefix):
		return artifactTTLMs, "private"
	default: // stats://, diagnostics://, and anything unknown
		return 0, "private"
	}
}
