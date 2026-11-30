package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
)

// Cost confirmation for research_panel, as a multi round-trip request (MCP
// 2026-07-28, SEP-2322). When RESEARCH_PANEL_CONFIRM_ABOVE_COST_USD is set and a
// call's pre-flight estimate is above it, the first response asks the user to
// confirm; the client answers and retries the same call, which then runs. No
// model is queried before the user says yes.
//
// Only clients that declare elicitation are asked. Everyone else, and every
// deployment that leaves the threshold at 0, behaves as before.

const (
	panelConfirmKey = "confirm_cost"
	panelConfirmTTL = 10 * time.Minute
)

// canElicit reports whether the client declared elicitation. For 2026-07-28
// requests this reads the per-request capabilities in _meta.
func canElicit(req *mcp.CallToolRequest) bool {
	if req == nil {
		return false
	}
	caps := req.ClientCapabilities()
	return caps != nil && caps.Elicitation != nil
}

// panelCallDigest identifies what was asked, so a confirmation for one question
// cannot be replayed to run another.
func panelCallDigest(question string, panel []ModelProvider) string {
	ids := make([]string, 0, len(panel))
	for _, m := range panel {
		ids = append(ids, m.Name()+"/"+m.ModelID())
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(question + "\x00" + strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

// confirmPanelCost returns nil when the call may run. Otherwise it returns the
// result to send back: either an input-required result asking the user, or a
// tool error when they declined or the confirmation is bad.
func confirmPanelCost(ctx context.Context, req *mcp.CallToolRequest, signer *StateSigner, estimatedUSD float64, question string, panel []ModelProvider) *mcp.CallToolResult {
	if signer == nil || !canElicit(req) {
		return nil // cannot ask safely or at all: keep the existing behavior
	}
	want := stateClaims{
		Tool:   "research_panel",
		Tenant: auth.TenantIDFromContext(ctx),
		User:   auth.UserIDFromContext(ctx),
		Digest: panelCallDigest(question, panel),
	}

	ask := func() *mcp.CallToolResult {
		return &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{panelConfirmKey: &mcp.ElicitParams{
				Mode: "form",
				Message: fmt.Sprintf("research_panel will query %d models. Estimated cost is about $%.4f. Run it?",
					len(panel), estimatedUSD),
				RequestedSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"proceed": map[string]any{"type": "boolean", "title": "Run the panel", "default": false},
					},
					"required": []string{"proceed"},
				},
			}},
			RequestState: signer.Sign(want, panelConfirmTTL),
		}
	}

	state := req.Params.RequestState
	if state == "" {
		return ask() // first round
	}
	if err := signer.Verify(state, want); err != nil {
		return toolError("the cost confirmation is invalid or has expired. Call research_panel again. No models were called.")
	}
	answer, ok := req.Params.InputResponses[panelConfirmKey].(*mcp.ElicitResult)
	if !ok {
		return ask() // retry without an answer: ask again
	}
	if answer.Action != "accept" || answer.Content["proceed"] != true {
		return toolError("cancelled: the estimated cost was not confirmed. No models were called.")
	}
	return nil
}
