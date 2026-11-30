package tools

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestUnconfiguredProviderHint: a provider that points at your own server is
// told to set its URL, not an API key. Other providers keep the generic hint.
func TestUnconfiguredProviderHint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		provider string
		want     string
		notWant  string
	}{
		{"degoog", "DEGOOG_URL", "API key"},
		{"searxng", "SEARXNG_URL", "API key"},
		{"brave", "API key", "_URL"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			t.Parallel()
			_, res := callTool(t, setupTestDeps(), "web_search", map[string]any{"query": "x", "provider": tc.provider})
			if !res.IsError {
				t.Fatalf("want an error for an unconfigured %s", tc.provider)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) || strings.Contains(text, tc.notWant) {
				t.Errorf("message = %q, want it to contain %q and not %q", text, tc.want, tc.notWant)
			}
			if !strings.Contains(text, "not configured") {
				t.Errorf("message = %q, want it to say the provider is not configured", text)
			}
		})
	}
}
