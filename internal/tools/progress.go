package tools

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Progress notifications (MCP spec: utilities/progress). A client opts in by
// sending a progressToken in the request's _meta. Without one nothing is sent.
// Over the 2026-07-28 HTTP transport the notifications ride the response stream
// of the request they belong to, so this works on a stateless server.
//
// Rules the spec sets, enforced here:
//   - the progress value increases with every notification (Step only counts up);
//   - nothing is sent after the request completes (Close, deferred by the tool);
//   - only a token the client supplied is ever used.

type progressKey struct{}

// progress reports whole steps toward a known total. A nil *progress is valid
// and does nothing, so call sites never need a nil check.
type progress struct {
	mu      sync.Mutex
	ctx     context.Context
	session *mcp.ServerSession
	token   any
	total   float64
	done    float64
	closed  bool
}

// newProgress returns a reporter for a tool call, or nil when the client sent no
// progressToken. total is the number of steps the tool expects to take.
func newProgress(ctx context.Context, req *mcp.CallToolRequest, total int) *progress {
	if req == nil || req.Params == nil || req.Session == nil {
		return nil
	}
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	return &progress{ctx: ctx, session: req.Session, token: token, total: float64(total)}
}

// Step records one finished step and tells the client. Safe for concurrent use;
// the lock also keeps notifications in increasing order.
func (p *progress) Step(message string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// At the total, further steps (refill pages) stay silent: the value must
	// keep increasing, and it must not pass the total.
	if p.closed || p.ctx.Err() != nil || p.done >= p.total {
		return
	}
	p.done++
	// A failed send means the client went away; the request context is
	// cancelled too, so there is nothing useful to do with the error.
	_ = p.session.NotifyProgress(p.ctx, &mcp.ProgressNotificationParams{
		ProgressToken: p.token,
		Progress:      p.done,
		Total:         p.total,
		Message:       message,
	})
}

// Close stops all further notifications. Tools defer it so a goroutine that
// finishes after the result is built cannot send a late notification.
func (p *progress) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
}

// withProgress carries the reporter to code that has only a context, such as
// the scrape workers.
func withProgress(ctx context.Context, p *progress) context.Context {
	if p == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, p)
}

// progressFrom returns the reporter in ctx, or nil.
func progressFrom(ctx context.Context) *progress {
	p, _ := ctx.Value(progressKey{}).(*progress)
	return p
}
