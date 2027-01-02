package tools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNetworkSettingErrorsAreNotRetryable(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf(`tavily: Post "https://api.tavily.com/search": tls: failed to verify certificate: x509: certificate signed by unknown authority`)
	for name, res := range map[string]*mcp.CallToolResult{
		"search": upstreamErrorResponse("search", err),
	} {
		text := res.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, `"retryable":false`) || !strings.Contains(text, "certificate store") {
			t.Errorf("%s: %s", name, text)
		}
	}
}
