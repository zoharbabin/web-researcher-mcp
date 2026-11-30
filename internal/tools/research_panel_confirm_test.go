package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/auth"
	"github.com/zoharbabin/web-researcher-mcp/internal/config"
)

// confirmFixture is research_panel with two priced mock models, so the
// pre-flight estimate is above zero, and a counter of model calls.
func confirmFixture(t *testing.T, confirmAbove float64) (Dependencies, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	deps := setupTestDeps()
	deps.ResearchPanelProviders = []ModelProvider{
		&mockModelProvider{name: "mock-a", modelID: "model-a", text: "blue", calls: calls},
		&mockModelProvider{name: "mock-b", modelID: "model-b", text: "blue", calls: calls},
	}
	guard, err := NewPanelCostGuard(config.ResearchPanelConfig{ConfirmAboveCostUSD: confirmAbove}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.Prices = PriceTable{
		"mock-a/model-a": {InputPer1K: 1, OutputPer1K: 1}, // about $1 per member
		"mock-b/model-b": {InputPer1K: 1, OutputPer1K: 1},
	}
	deps.ResearchPanelCost = guard
	deps.MRTRSigner, _ = NewStateSigner("confirm-test-key-confirm-test-key")
	return deps, calls
}

// elicitingClient connects a client that declares elicitation and answers with
// the given handler. asked counts how many times the user was asked.
func elicitingClient(ctx context.Context, t *testing.T, srv *mcp.Server, answer func(*mcp.ElicitRequest) *mcp.ElicitResult) (*mcp.ClientSession, *atomic.Int64) {
	t.Helper()
	asked := &atomic.Int64{}
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "eliciting", Version: "1"}, &mcp.ClientOptions{
		ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			asked.Add(1)
			return answer(r), nil
		},
	})
	sess, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, asked
}

func panelArgs() map[string]any {
	return map[string]any{"query": "What is the sky's color?", "use_cache": false}
}

func accept(proceed bool) func(*mcp.ElicitRequest) *mcp.ElicitResult {
	return func(*mcp.ElicitRequest) *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"proceed": proceed}}
	}
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("result has no content")
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func TestPanelConfirm_AcceptedRunsTheModels(t *testing.T) {
	deps, calls := confirmFixture(t, 0.5)
	ctx := context.Background()
	sess, asked := elicitingClient(ctx, t, createTestServer(deps), accept(true))

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()})
	if err != nil || res.IsError {
		t.Fatalf("call failed: %v %v", err, res)
	}
	if asked.Load() != 1 {
		t.Errorf("user was asked %d times, want once", asked.Load())
	}
	if calls.Load() != 2 {
		t.Errorf("models called %d times, want 2 after the user said yes", calls.Load())
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil || out["panel"] == nil {
		t.Errorf("expected the normal panel result, got %q", resultText(t, res))
	}
}

func TestPanelConfirm_DeclinedCallsNoModel(t *testing.T) {
	cases := map[string]func(*mcp.ElicitRequest) *mcp.ElicitResult{
		"accept with proceed=false": accept(false),
		"decline":                   func(*mcp.ElicitRequest) *mcp.ElicitResult { return &mcp.ElicitResult{Action: "decline"} },
		"cancel":                    func(*mcp.ElicitRequest) *mcp.ElicitResult { return &mcp.ElicitResult{Action: "cancel"} },
		"accept with no content":    func(*mcp.ElicitRequest) *mcp.ElicitResult { return &mcp.ElicitResult{Action: "accept"} },
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			deps, calls := confirmFixture(t, 0.5)
			ctx := context.Background()
			sess, asked := elicitingClient(ctx, t, createTestServer(deps), answer)

			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()})
			if err != nil {
				t.Fatalf("call failed: %v", err)
			}
			if !res.IsError {
				t.Errorf("a refused confirmation must be a tool error, got %q", resultText(t, res))
			}
			if asked.Load() != 1 || calls.Load() != 0 {
				t.Errorf("asked %d times and called %d models; want 1 and 0", asked.Load(), calls.Load())
			}
		})
	}
}

func TestPanelConfirm_MessageStatesTheCost(t *testing.T) {
	deps, _ := confirmFixture(t, 0.5)
	ctx := context.Background()
	var mu sync.Mutex
	var msg string
	sess, _ := elicitingClient(ctx, t, createTestServer(deps), func(r *mcp.ElicitRequest) *mcp.ElicitResult {
		mu.Lock()
		msg = r.Params.Message
		mu.Unlock()
		return &mcp.ElicitResult{Action: "decline"}
	})
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(msg, "2 models") || !strings.Contains(msg, "$") {
		t.Errorf("confirmation message %q should name the model count and a dollar estimate", msg)
	}
}

// Behavior stays as before in every case where asking makes no sense.
func TestPanelConfirm_NotAskedWhenItShouldNot(t *testing.T) {
	ctx := context.Background()

	t.Run("threshold off", func(t *testing.T) {
		deps, calls := confirmFixture(t, 0)
		sess, asked := elicitingClient(ctx, t, createTestServer(deps), accept(true))
		if res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()}); err != nil || res.IsError {
			t.Fatalf("call failed: %v %v", err, res)
		}
		if asked.Load() != 0 || calls.Load() != 2 {
			t.Errorf("asked %d, called %d; want 0 and 2", asked.Load(), calls.Load())
		}
	})

	t.Run("estimate below the threshold", func(t *testing.T) {
		deps, calls := confirmFixture(t, 1000)
		sess, asked := elicitingClient(ctx, t, createTestServer(deps), accept(true))
		if res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()}); err != nil || res.IsError {
			t.Fatalf("call failed: %v %v", err, res)
		}
		if asked.Load() != 0 || calls.Load() != 2 {
			t.Errorf("asked %d, called %d; want 0 and 2", asked.Load(), calls.Load())
		}
	})

	t.Run("client cannot elicit", func(t *testing.T) {
		deps, calls := confirmFixture(t, 0.5)
		sess := connectTestClient(ctx, t, createTestServer(deps)) // no ElicitationHandler
		defer sess.Close()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()})
		if err != nil || res.IsError {
			t.Fatalf("a client that cannot be asked must still get its answer: %v %v", err, res)
		}
		if calls.Load() != 2 {
			t.Errorf("called %d models, want 2", calls.Load())
		}
	})

	t.Run("no signer configured", func(t *testing.T) {
		deps, calls := confirmFixture(t, 0.5)
		deps.MRTRSigner = nil
		sess, asked := elicitingClient(ctx, t, createTestServer(deps), accept(true))
		if res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()}); err != nil || res.IsError {
			t.Fatalf("call failed: %v %v", err, res)
		}
		if asked.Load() != 0 || calls.Load() != 2 {
			t.Errorf("asked %d, called %d; want 0 and 2", asked.Load(), calls.Load())
		}
	})
}

// The hard cost cap still wins: a call over the cap is refused outright and the
// user is never asked to approve something that is not allowed.
func TestPanelConfirm_HardCapIsCheckedFirst(t *testing.T) {
	deps, calls := confirmFixture(t, 0.5)
	deps.ResearchPanelCost.MaxCallUSD = 0.01
	ctx := context.Background()
	sess, asked := elicitingClient(ctx, t, createTestServer(deps), accept(true))
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "research_panel", Arguments: panelArgs()})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || asked.Load() != 0 || calls.Load() != 0 {
		t.Errorf("isError=%v asked=%d calls=%d; want a refusal with no question and no model calls", res.IsError, asked.Load(), calls.Load())
	}
}

// Calling confirmPanelCost directly covers the retry paths a real client can't
// easily forge: tampered, expired, replayed for another question or user.
func TestConfirmPanelCost_RetryValidation(t *testing.T) {
	signer, _ := NewStateSigner("direct-test-key-direct-test-key!")
	panel := []ModelProvider{&mockModelProvider{name: "mock-a", modelID: "model-a"}}
	// A 2026-07-28 client declares what it can do in the request _meta.
	build := func(state string, responses mcp.InputResponseMap) *mcp.CallToolRequest {
		return &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
			Meta: mcp.Meta{"io.modelcontextprotocol/clientCapabilities": map[string]any{
				"elicitation": map[string]any{"form": map[string]any{}},
			}},
			Name:           "research_panel",
			RequestState:   state,
			InputResponses: responses,
		}}
	}
	ctx := context.Background()

	first := confirmPanelCost(ctx, build("", nil), signer, 1, "q", panel)
	if first == nil || first.RequestState == "" || first.InputRequests[panelConfirmKey] == nil {
		t.Fatalf("first round should ask: %+v", first)
	}
	yes := mcp.InputResponseMap{panelConfirmKey: &mcp.ElicitResult{Action: "accept", Content: map[string]any{"proceed": true}}}

	if res := confirmPanelCost(ctx, build(first.RequestState, yes), signer, 1, "q", panel); res != nil {
		t.Errorf("valid confirmation should let the call run, got %+v", res)
	}
	for name, tc := range map[string]struct {
		state    string
		question string
	}{
		"tampered state":   {first.RequestState + "x", "q"},
		"garbage state":    {"not-a-token", "q"},
		"another question": {first.RequestState, "a different question"},
	} {
		res := confirmPanelCost(ctx, build(tc.state, yes), signer, 1, tc.question, panel)
		if res == nil || !res.IsError {
			t.Errorf("%s: want a tool error, got %+v", name, res)
		}
	}
	// A retry that carries a valid state but no answer asks again.
	if res := confirmPanelCost(ctx, build(first.RequestState, nil), signer, 1, "q", panel); res == nil || res.InputRequests[panelConfirmKey] == nil {
		t.Errorf("missing answer should re-ask, got %+v", res)
	}
	// A different caller cannot use someone else's confirmation.
	other := context.WithValue(ctx, auth.ContextKeyUserID, "someone-else")
	if res := confirmPanelCost(other, build(first.RequestState, yes), signer, 1, "q", panel); res == nil || !res.IsError {
		t.Errorf("another user's state must be refused, got %+v", res)
	}
}
