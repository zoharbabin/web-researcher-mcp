package scraper

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher/flags"

	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
)

// skipIfNoChrome skips a test when no real Chromium/Chrome binary is
// reachable on the host, mirroring the autodetect behind chromeAvailable() —
// these tests launch a real browser process and cannot run in an environment
// with no browser installed (e.g. a minimal CI image).
func skipIfNoChrome(t *testing.T) {
	t.Helper()
	if !chromeAvailable() {
		t.Skip("no chromium/chrome binary found on this host")
	}
}

// resetPool clears the package-level singleton so each test starts from a
// clean, un-launched state and leaves no browser process behind for the next
// test in the package.
func resetPool(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		closeBrowserPool()
		pool = nil
		poolOnce = sync.Once{}
	})
	pool = nil
	poolOnce = sync.Once{}
}

// TestBrowserPoolCloseIdempotent proves rule 3.5 (issue #407 / #393): closing
// the browser pool twice in succession — e.g. once from a defer and once from
// an explicit shutdown path — must not panic or block forever.
func TestBrowserPoolCloseIdempotent(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	bp := getBrowserPool("", false, nil, 1, 0)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}

	bp.close()
	bp.close() // must not panic on the already-nil browser/launcher
}

// TestBrowserPoolCleanupRemovesUserDataDir proves rule 6.1 (issue #407 /
// #393): closing the pool calls launcher.Cleanup(), which removes the
// browser's UserDataDir (cached cookies/page content) from disk — closing the
// SOC 2 confidentiality gap where a killed-but-not-cleaned-up browser leaves
// session data behind indefinitely.
func TestBrowserPoolCleanupRemovesUserDataDir(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	bp := getBrowserPool("", false, nil, 1, 0)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}
	userDataDir := bp.launcher.Get(flags.UserDataDir)
	if userDataDir == "" {
		t.Fatal("expected launcher to have a non-empty UserDataDir")
	}
	if _, err := os.Stat(userDataDir); err != nil {
		t.Fatalf("expected UserDataDir to exist before close: %v", err)
	}

	bp.close()

	if _, err := os.Stat(userDataDir); !os.IsNotExist(err) {
		t.Errorf("expected UserDataDir %q to be removed after close, stat err = %v", userDataDir, err)
	}
}

// TestBrowserPoolIdleTimeoutCloses proves #460's fix: a browser pool armed
// with a short idle timeout closes itself — killing the Chromium process —
// after no getBrowserPool call touches it within that window, instead of
// staying open for the full server lifetime.
func TestBrowserPoolIdleTimeoutCloses(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	const idleTimeout = 150 * time.Millisecond
	bp := getBrowserPool("", false, nil, 1, idleTimeout)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		bp.mu.Lock()
		closed := bp.browser == nil
		bp.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("browser pool did not auto-close within the deadline after going idle")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestBrowserPoolIdleTimeoutResetsOnUse proves the idle timer is re-armed by
// every getBrowserPool call, not just the first: a pool touched more often
// than its idle timeout must stay open across that whole span, not close
// partway through because the ORIGINAL timer (from launch) fired.
func TestBrowserPoolIdleTimeoutResetsOnUse(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	// A generous idleTimeout with a small sleep fraction (rather than half)
	// keeps this robust on loaded CI runners: a sleep intended to be well
	// inside the window must not be able to overshoot it under scheduling
	// delay, which would make the test intermittently fail even when the
	// implementation is correct.
	const idleTimeout = 1 * time.Second
	bp := getBrowserPool("", false, nil, 1, idleTimeout)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}

	// Touch well inside the idle window, several times, for longer than the
	// idle timeout itself would allow if it were not being reset.
	for i := 0; i < 4; i++ {
		time.Sleep(idleTimeout / 5)
		bp2 := getBrowserPool("", false, nil, 1, idleTimeout)
		bp2.mu.Lock()
		alive := bp2.browser != nil
		bp2.mu.Unlock()
		if !alive {
			t.Fatalf("browser pool closed after repeated touches within the idle window (iteration %d)", i)
		}
	}
}

// TestBrowserPoolIdleTimeoutDoesNotFireDuringActiveUse proves the #460
// follow-up fix: acquire() disarms the idle timer for the duration of an
// in-progress operation, so an idle timeout shorter than that operation
// cannot close the browser out from under it. Without the fix, the timer
// armed by getBrowserPool would fire mid-"scrape" and close bp.browser while
// acquire() still holds it checked out.
func TestBrowserPoolIdleTimeoutDoesNotFireDuringActiveUse(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	const idleTimeout = 50 * time.Millisecond
	bp := getBrowserPool("", false, nil, 1, idleTimeout)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}

	browser := bp.acquire()
	if browser == nil {
		t.Fatal("acquire() returned nil browser")
	}

	// Longer than idleTimeout: if the timer were still armed, it would have
	// fired and closed the pool well before this returns.
	time.Sleep(idleTimeout * 4)

	bp.mu.Lock()
	stillOpen := bp.browser != nil
	bp.mu.Unlock()
	if !stillOpen {
		t.Fatal("browser pool closed while acquire() held it checked out")
	}

	bp.release()

	deadline := time.Now().Add(5 * time.Second)
	for {
		bp.mu.Lock()
		closed := bp.browser == nil
		bp.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("browser pool did not auto-close within the deadline after release()")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestBrowserPoolIdleTimeoutZeroDisabled proves idleTimeout=0 (the
// PipelineConfig zero value, and BROWSER_IDLE_TIMEOUT=0 at the config layer)
// disables the auto-close timer entirely — the pre-#460 behavior every other
// test in this file relies on.
func TestBrowserPoolIdleTimeoutZeroDisabled(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	bp := getBrowserPool("", false, nil, 1, 0)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}

	time.Sleep(300 * time.Millisecond)

	bp.mu.Lock()
	alive := bp.browser != nil
	bp.mu.Unlock()
	if !alive {
		t.Error("expected browser pool to stay open indefinitely with idleTimeout=0, but it closed")
	}
}

// TestScrapeBrowserNotFoundDetected is the regression test for issue #432:
// a genuine HTTP 404 on the main document (e.g. a dead DOI-resolver landing
// page) rendered by the browser tier must be reported as ErrNotFound, not
// returned as if the dead page's HTML were real content.
func TestScrapeBrowserNotFoundDetected(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html><body><h1>Page Not Found</h1><p>The requested article could not be located.</p></body></html>"))
	}))
	defer ts.Close()

	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	result, err := p.scrapeBrowser(context.Background(), ts.URL, 10000, false)
	if err == nil {
		t.Fatalf("expected an error for a 404 main document, got a successful result: %+v", result)
	}
	var se *ScrapeError
	if !errors.As(err, &se) {
		t.Fatalf("expected a *ScrapeError, got %T: %v", err, err)
	}
	if se.Kind != ErrNotFound {
		t.Errorf("Kind = %v, want ErrNotFound", se.Kind)
	}
	if se.Tier != "browser" {
		t.Errorf("Tier = %q, want browser", se.Tier)
	}
}

// TestScrapeBrowserSuccessStillWorks proves the 404-detection subscription
// added for issue #432 does not regress the ordinary 200 path — content is
// still extracted normally.
func TestScrapeBrowserSuccessStillWorks(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>` +
			strings.Repeat("Real article content that is long enough to extract. ", 5) +
			`</p></article></body></html>`))
	}))
	defer ts.Close()

	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	result, err := p.scrapeBrowser(context.Background(), ts.URL, 10000, false)
	if err != nil {
		t.Fatalf("unexpected error for a 200 response: %v", err)
	}
	if result == nil || len(result.Content) < 100 {
		t.Fatalf("expected extracted content, got: %+v", result)
	}
}

// TestScrapeBrowserRecoversFromCrash is the regression test for issue #464:
// getBrowserPool must detect a dead CDP connection (Chromium crashed via OOM,
// a malicious page, or a Chromium bug) and relaunch, rather than handing a
// caller a non-nil *rod.Browser pointing at a dead process. Before this fix,
// scrapeBrowser's own 30s context would eventually expire against the dead
// connection and the call would fail with a context/deadline error; after
// the fix it transparently relaunches and succeeds instead.
//
// It launches the pool, kills the real underlying Chromium OS process (a
// real process kill — not a mock — the actual crash scenario described in
// the issue), then asserts the next scrapeBrowser call succeeds rather than
// erroring out. Wall-clock time is not asserted tightly against the 30s
// figure from the issue: launching a fresh Chromium in this test environment
// (see the multi-second launch times of the sibling tests in this file) can
// itself take longer than 30s in a cold/throttled sandbox, and getBrowserPool
// has no ctx parameter — the liveness check and relaunch are not bounded by
// scrapeBrowser's own timeout. A generous outer bound below still catches a
// genuine infinite hang; the load-bearing assertion is that the call
// succeeds at all instead of returning the old timeout/connection error.
func TestScrapeBrowserRecoversFromCrash(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>` +
			strings.Repeat("Real article content that is long enough to extract. ", 5) +
			`</p></article></body></html>`))
	}))
	defer ts.Close()

	// Prime the pool with a live browser.
	bp := getBrowserPool("", false, nil, 1, 0)
	if bp.browser == nil {
		t.Fatalf("browser pool failed to launch: %v", bp.initErr)
	}
	pid := bp.launcher.PID()
	if pid == 0 {
		t.Fatal("expected a non-zero launcher PID")
	}

	// Simulate the crash: kill the real Chromium process out from under the
	// pool. bp.browser stays non-nil — this is exactly the state issue #464
	// describes; only a liveness check (not a nil check) can detect it.
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("os.FindProcess(%d) failed: %v", pid, err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("failed to kill browser process %d: %v", pid, err)
	}
	// Wait for the kill to actually take effect — i.e. for the liveness probe
	// itself to start observing a dead connection — instead of a fixed sleep,
	// which can race the OS/websocket teardown and make this test flaky.
	const teardownPollTimeout = 5 * time.Second
	teardownDeadline := time.Now().Add(teardownPollTimeout)
	for {
		bp.mu.Lock()
		dead := !bp.connectedLocked()
		bp.mu.Unlock()
		if dead {
			break
		}
		if time.Now().After(teardownDeadline) {
			t.Fatalf("browser connection still reports alive %s after killing pid %d", teardownPollTimeout, pid)
		}
		time.Sleep(20 * time.Millisecond)
	}

	start := time.Now()
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	result, scrapeErr := p.scrapeBrowser(context.Background(), ts.URL, 10000, false)
	elapsed := time.Since(start)

	// Smoke bound: catches a genuine infinite/multi-minute hang without being
	// tightly coupled to this sandbox's own Chromium cold-launch overhead.
	const maxBound = 90 * time.Second
	if elapsed > maxBound {
		t.Errorf("scrapeBrowser took %s to recover from a browser crash, want <= %s", elapsed, maxBound)
	}

	if scrapeErr != nil {
		t.Fatalf("expected scrapeBrowser to recover and succeed after a browser crash, got error after %s: %v", elapsed, scrapeErr)
	}
	if result == nil || len(result.Content) < 100 {
		t.Fatalf("expected extracted content after recovery, got: %+v", result)
	}

	// The relaunch must have produced a genuinely new, live browser/launcher
	// (issue #464's fix relaunches rather than reusing dead state).
	newBP := getBrowserPool("", false, nil, 1, 0)
	if newBP.launcher == nil || newBP.launcher.PID() == pid {
		t.Errorf("expected a new launcher PID after recovery, still have old PID %d", pid)
	}
}

func browserCookieTestPipeline(allowPrivate bool) *Pipeline {
	return NewPipeline(PipelineConfig{AllowPrivateIPs: allowPrivate, MaxBrowserConcurrency: 1})
}

// TestBrowserValidatesBeforeSetCookies: a cookie-bearing browser scrape of a
// blocked host fails before Chromium is given any cookie or makes any request.
func TestBrowserValidatesBeforeSetCookies(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	srv := newCookieServer(t, nil)
	p := browserCookieTestPipeline(false)
	ctx := WithCookies(context.Background(), []cookievault.Cookie{hostOnly("sid", "SECRET", srv.host())})
	_, err := p.scrapeBrowser(ctx, srv.URL+"/", 5000, false)
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("err = %v, want a blocked error", err)
	}
	if n := len(srv.cookieHeaders()); n != 0 {
		t.Errorf("server received %d request(s) from a blocked scrape", n)
	}
}

// TestBrowserVaultScrapeUsesFreshIncognito: cookies reach the page, and neither a
// later anonymous scrape nor a later scrape with other cookies sees them.
func TestBrowserVaultScrapeUsesFreshIncognito(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	srv := newCookieServer(t, nil)
	p := browserCookieTestPipeline(true)
	bg := context.Background()

	withA := WithCookies(bg, []cookievault.Cookie{hostOnly("sid", "ALPHA", srv.host())})
	resA, err := p.scrapeBrowser(withA, srv.URL+"/a", 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resA.Content, "sid=ALPHA") {
		t.Fatalf("page did not receive the cookie: %.200s", resA.Content)
	}

	resAnon, err := p.scrapeBrowser(bg, srv.URL+"/anon", 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(resAnon.Content, "ALPHA") {
		t.Errorf("anonymous browser scrape saw the vault cookie: %.200s", resAnon.Content)
	}

	withB := WithCookies(bg, []cookievault.Cookie{hostOnly("sid", "BETA", srv.host())})
	resB, err := p.scrapeBrowser(withB, srv.URL+"/b", 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(resB.Content, "sid=BETA") || strings.Contains(resB.Content, "ALPHA") {
		t.Errorf("second vault scrape wrong: %.200s", resB.Content)
	}
}

// TestBrowserBlocksRedirectToBlockedHost: a main-frame redirect to a blocked
// host is refused before Chromium sends it, so cookies cannot follow it.
func TestBrowserBlocksRedirectToBlockedHost(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	srv := newCookieServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://metadata.google.internal/computeMetadata/v1/", http.StatusFound)
	})
	p := browserCookieTestPipeline(true)
	ctx := WithCookies(context.Background(), []cookievault.Cookie{hostOnly("sid", "SECRET", srv.host())})
	_, err := p.scrapeBrowser(ctx, srv.URL+"/", 5000, false)
	if err == nil || !strings.Contains(err.Error(), "BLOCKED_BY_CLIENT") {
		t.Fatalf("err = %v, want the redirect refused by the guard", err)
	}
}

// An app that answers 404 for its own deep link and then draws the page is read
// like a person reads it. A drawn or written not-found page is still not_found.
func TestScrapeBrowser404Apps(t *testing.T) {
	skipIfNoChrome(t)
	shell := func(draw string) string {
		return `<html><head><title>Shop</title></head><body><noscript>You need JavaScript.</noscript><div id="root"></div><script>` +
			`document.getElementById("root").innerHTML = "` + draw + `";</script></body></html>`
	}
	items := "<main><p>" + strings.Repeat("Blue backpack with two pockets and a laptop sleeve. ", 6) + "</p></main>"
	for _, tt := range []struct {
		name, body string
		found      bool
	}{
		{"app draws the page", shell(items), true},
		{"app draws a small page", shell("<main><h1>Your cart</h1><p>Quantity and description of each item. Continue shopping or go on to checkout when you are ready to pay.</p></main>"), true},
		{"app draws not found", shell("<main><h1>Page not found</h1>" + items + "</main>"), false},
		{"app draws nothing", shell(""), false},
		{"minified error page with a menu", "<html><body><nav>" + strings.Repeat("<a href=/x>Home</a><a href=/y>Our shop</a>", 12) + "</nav><main><p>Diese Seite wurde leider entfernt.</p></main><script>var a=1;</script></body></html>", false},
		{"short error page with a script", "<html><body><main><p>Oops! The page you are looking for has been removed or is temporarily unavailable.</p></main><script>var a=1;</script></body></html>", false},
		{"Chinese error page with a script", "<html><head><meta charset=\"utf-8\"></head><body><main><p>" + strings.Repeat("抱歉，您访问的页面不存在。", 8) + "</p></main><script>var a=1;</script></body></html>", false},
		{"written error page with a script", "<html><body><main><p>" + strings.Repeat("We are sorry, this item was removed from the shop. ", 6) + "</p></main><script>var a=1;</script></body></html>", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetPool(t)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer ts.Close()

			p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, ChromeNoSandbox: os.Getenv("CI") != "" && runtime.GOOS == "linux"})
			res, err := p.scrapeBrowser(context.Background(), ts.URL+"/inventory.html", 10000, false)
			if tt.found {
				if err != nil || res == nil || res.HTTPStatus != http.StatusNotFound || res.Content == "" {
					t.Fatalf("res %+v, err %v, want the drawn page marked 404", res, err)
				}
				return
			}
			var se *ScrapeError
			if !errors.As(err, &se) || se.Kind != ErrNotFound {
				t.Fatalf("res %+v, err %v, want not_found", res, err)
			}
		})
	}
}

// A page with no <title> must not wait for one.
func TestScrapeBrowserNoTitleDoesNotStall(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><p>short</p></body></html>"))
	}))
	defer ts.Close()

	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, ChromeNoSandbox: os.Getenv("CI") != "" && runtime.GOOS == "linux"})
	start := time.Now()
	if _, err := p.scrapeBrowser(context.Background(), ts.URL, 10000, false); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %s, want no wait for a missing title", took)
	}
}

// Some static hosts answer 404 with a script that moves to the app's own page,
// which throws the 404 response away.
func TestScrapeBrowser404Redirect(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	items := strings.Repeat("Blue backpack with two pockets and a laptop sleeve. ", 6)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/inventory.html" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<html><head><script>location.replace("/");</script></head><body></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<html><body><div id="root"></div><script>document.getElementById("root").innerHTML="<main><p>` + items + `</p></main>";</script></body></html>`))
	}))
	defer ts.Close()

	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, ChromeNoSandbox: os.Getenv("CI") != "" && runtime.GOOS == "linux"})
	res, err := p.scrapeBrowser(context.Background(), ts.URL+"/inventory.html", 10000, false)
	if err != nil || res == nil || res.HTTPStatus != http.StatusNotFound || !strings.Contains(res.Content, "backpack") {
		t.Fatalf("res %+v, err %v, want the drawn page marked 404", res, err)
	}
}
