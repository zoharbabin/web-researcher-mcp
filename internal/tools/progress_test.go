package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zoharbabin/web-researcher-mcp/internal/scraper"
)

// progressRecorder is a client that records every progress notification.
type progressRecorder struct {
	mu   sync.Mutex
	got  []mcp.ProgressNotificationParams
	sess *mcp.ClientSession
}

func (r *progressRecorder) snapshot() []mcp.ProgressNotificationParams {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]mcp.ProgressNotificationParams(nil), r.got...)
}

func connectRecordingClient(ctx context.Context, t *testing.T, srv *mcp.Server) *progressRecorder {
	t.Helper()
	rec := &progressRecorder{}
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "progress-client", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			rec.mu.Lock()
			rec.got = append(rec.got, *req.Params)
			rec.mu.Unlock()
		},
	})
	sess, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	rec.sess = sess
	t.Cleanup(func() { _ = sess.Close() })
	return rec
}

func callWithToken(ctx context.Context, rec *progressRecorder, name string, args map[string]any, token any) (*mcp.CallToolResult, error) {
	p := &mcp.CallToolParams{Name: name, Arguments: args}
	if token != nil {
		p.SetProgressToken(token)
	}
	return rec.sess.CallTool(ctx, p)
}

// assertIncreasing checks the spec rules: every notification carries our token,
// progress strictly increases, and progress never passes a known total.
func assertIncreasing(t *testing.T, got []mcp.ProgressNotificationParams, token any) {
	t.Helper()
	last := 0.0
	for i, n := range got {
		// JSON turns an integer token into a float64; compare how it prints.
		if fmt.Sprint(n.ProgressToken) != fmt.Sprint(token) {
			t.Errorf("notification %d has token %v, want %v", i, n.ProgressToken, token)
		}
		if n.Progress <= last {
			t.Errorf("notification %d: progress %v did not increase past %v", i, n.Progress, last)
		}
		if n.Total != 0 && n.Progress > n.Total {
			t.Errorf("notification %d: progress %v is past total %v", i, n.Progress, n.Total)
		}
		last = n.Progress
	}
}

func TestProgress_NilReporterIsSafe(t *testing.T) {
	t.Parallel()
	var p *progress
	p.Step("x")
	p.Close()
	if progressFrom(withProgress(context.Background(), nil)) != nil {
		t.Error("a nil reporter must not be stored in the context")
	}
}

func TestProgress_NoTokenNoReporter(t *testing.T) {
	t.Parallel()
	if p := newProgress(context.Background(), nil, 3); p != nil {
		t.Error("expected nil reporter for a nil request")
	}
	if p := newProgress(context.Background(), &mcp.CallToolRequest{}, 3); p != nil {
		t.Error("expected nil reporter when the request carries no session or token")
	}
}

func TestSearchAndScrapeProgress(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "ok", "/3": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3")}
	ctx := context.Background()
	rec := connectRecordingClient(ctx, t, createTestServer(refillDeps(p)))

	res, err := callWithToken(ctx, rec, "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3}, "tok-1")
	if err != nil || res.IsError {
		t.Fatalf("call failed: %v %v", err, res)
	}
	time.Sleep(200 * time.Millisecond) // anything sent late would show up now
	got := rec.snapshot()

	// one step for the search, one per page in the first wave
	if len(got) != 4 {
		t.Fatalf("got %d notifications, want 4: %+v", len(got), got)
	}
	assertIncreasing(t, got, "tok-1")
	if got[len(got)-1].Progress != got[len(got)-1].Total {
		t.Errorf("last notification %v of %v: the work finished, progress should reach total", got[len(got)-1].Progress, got[len(got)-1].Total)
	}
	if got[0].Message == "" {
		t.Error("expected a message on the first notification")
	}
}

func TestSearchAndScrapeNoTokenSendsNothing(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1")}
	ctx := context.Background()
	rec := connectRecordingClient(ctx, t, createTestServer(refillDeps(p)))

	if res, err := callWithToken(ctx, rec, "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 1}, nil); err != nil || res.IsError {
		t.Fatalf("call failed: %v %v", err, res)
	}
	time.Sleep(100 * time.Millisecond)
	if got := rec.snapshot(); len(got) != 0 {
		t.Errorf("client sent no progressToken but received %d notifications", len(got))
	}
}

// A page that fails is replaced by a refill. Refill pages must not push
// progress past the total or repeat a value.
func TestSearchAndScrapeProgressWithRefill(t *testing.T) {
	base, _ := refillOrigin(t, map[string]string{"/1": "ok", "/2": "403", "/3": "ok", "/4": "ok", "/5": "ok"})
	p := &mockProviderWithURLs{urls: withBase(base, "/1", "/2", "/3", "/4", "/5")}
	ctx := context.Background()
	rec := connectRecordingClient(ctx, t, createTestServer(refillDeps(p)))

	if res, err := callWithToken(ctx, rec, "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 3}, 7); err != nil || res.IsError {
		t.Fatalf("call failed: %v %v", err, res)
	}
	time.Sleep(200 * time.Millisecond)
	got := rec.snapshot()
	if len(got) == 0 {
		t.Fatal("no notifications")
	}
	assertIncreasing(t, got, 7) // integer tokens are echoed as sent
}

func TestResearchPanelProgress(t *testing.T) {
	ctx := context.Background()
	rec := connectRecordingClient(ctx, t, createTestServer(setupTestDeps()))

	res, err := callWithToken(ctx, rec, "research_panel", map[string]any{"query": "What is the sky's color?", "use_cache": false}, "panel-1")
	if err != nil || res.IsError {
		t.Fatalf("call failed: %v %v", err, res)
	}
	time.Sleep(100 * time.Millisecond)
	got := rec.snapshot()
	if len(got) != 2 { // two mock panel members
		t.Fatalf("got %d notifications, want 2 (one per member): %+v", len(got), got)
	}
	assertIncreasing(t, got, "panel-1")
	if got[1].Progress != 2 || got[1].Total != 2 {
		t.Errorf("last notification = %v of %v, want 2 of 2", got[1].Progress, got[1].Total)
	}
}

// Many goroutines finishing together still produce strictly increasing values,
// and Close stops everything.
func TestProgress_ConcurrentStepsStayOrdered(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var seen []float64
	srv := mcp.NewServer(&mcp.Implementation{Name: "s", Version: "1"}, nil)
	const n = 40
	mcp.AddTool(srv, &mcp.Tool{Name: "burst", Description: "d"}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		p := newProgress(ctx, req, n)
		var wg sync.WaitGroup
		for i := 0; i < n+10; i++ { // more steps than total: extras are dropped
			wg.Add(1)
			go func() { defer wg.Done(); p.Step("s") }()
		}
		wg.Wait()
		p.Close()
		p.Step("after close") // must be dropped
		return &mcp.CallToolResult{}, nil, nil
	})
	rec := connectRecordingClient(ctx, t, srv)
	if _, err := callWithToken(ctx, rec, "burst", map[string]any{}, "b"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	for _, g := range rec.snapshot() {
		mu.Lock()
		seen = append(seen, g.Progress)
		mu.Unlock()
	}
	if len(seen) != n {
		t.Fatalf("got %d notifications, want exactly %d (extras and post-Close steps dropped)", len(seen), n)
	}
	for i, v := range seen {
		if v != float64(i+1) {
			t.Fatalf("notification %d has progress %v, want %d", i, v, i+1)
		}
	}
}

// Cancelling a call mid-scrape must stop the work and free the scrape slot, so
// the next call is not starved. MaxConcurrency 1 makes a leaked slot visible.
func TestCancelledScrapeReleasesTheSlot(t *testing.T) {
	var stuck atomic.Int32
	released := make(chan struct{}, 4)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fast" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(eiffelPageHTML))
			return
		}
		stuck.Add(1)
		<-r.Context().Done() // hangs until the scraper gives up
		released <- struct{}{}
	}))
	t.Cleanup(slow.Close)

	p := &mockProviderWithURLs{urls: []string{slow.URL + "/hang"}}
	deps := refillDeps(p)
	deps.Scraper = scraper.NewPipeline(scraper.PipelineConfig{
		MaxConcurrency: 1, AllowPrivateIPs: true, ChromePath: scraper.ChromeDisabled, JinaDisabled: true,
	})
	rec := connectRecordingClient(context.Background(), t, createTestServer(deps))

	callCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = callWithToken(callCtx, rec, "search_and_scrape", map[string]any{"query": "x", "num_results": 1}, nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for stuck.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if stuck.Load() == 0 {
		t.Fatal("the slow page was never requested")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled call did not return")
	}
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight page fetch was not cancelled")
	}

	// The single slot must be free again.
	p.urls = []string{slow.URL + "/fast"}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	res, err := callWithToken(ctx, rec, "search_and_scrape", map[string]any{"query": "Eiffel Tower", "num_results": 1}, nil)
	if err != nil || res.IsError {
		t.Fatalf("next call after a cancel failed (slot leaked?): %v %v", err, res)
	}
}
