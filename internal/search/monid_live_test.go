//go:build live

package search

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/zoharbabin/web-researcher-mcp/internal/circuit"
)

// TestMonidLive makes one call per routed endpoint. The youtube and reddit
// calls are free; the web call costs about $0.001. An empty result is accepted,
// because Monid answers "nothing found" for some free queries.
func TestMonidLive(t *testing.T) {
	key := os.Getenv("MONID_API_KEY")
	if key == "" {
		t.Skip("MONID_API_KEY not set")
	}
	p := NewMonidProvider(key, Deps{HTTPClient: &http.Client{}, Breaker: circuit.New(circuit.Config{})})
	cases := map[string]WebSearchParams{
		"youtube": {Query: "model context protocol tutorial", Site: "youtube.com", NumResults: 3},
		"reddit":  {Query: "best MCP servers", Site: "reddit.com", NumResults: 3},
		"web":     {Query: "model context protocol specification", NumResults: 3},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			results, err := p.Web(context.Background(), params)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range results {
				if r.Title == "" || r.URL == "" {
					t.Errorf("result without title or URL: %+v", r)
				}
			}
			t.Logf("%d results", len(results))
		})
	}
}
