package scraper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/go-rod/rod/lib/proto"
	"github.com/go-rod/stealth"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
)

type browserPool struct {
	proxy       string // the proxy flags the browser was started with
	mu          sync.Mutex
	browser     *rod.Browser
	bin         string // binary the browser runs
	launcher    *launcher.Launcher
	initErr     error
	idleTimeout time.Duration
	idleTimer   *time.Timer
	activeUses  int
	// scopes holds one browser context per route, for the scrapes that may
	// share connections, cache and cookies (see scopeFor).
	scopes map[scopeRoute]*rod.Browser
}

var (
	pool     *browserPool
	poolOnce sync.Once
)

// getBrowserPool returns the singleton browser pool, launching Chromium if it
// is not already running. idleTimeout (#460) is re-armed on every call that
// finds (or creates) a live browser: if no caller touches the pool again
// within idleTimeout, it is closed automatically, bounding how long a single
// browser-tier scrape pins a Chromium process — and its macOS Dock icon —
// after activity stops. Zero disables the idle-close timer.
func getBrowserPool(chromePath string, noSandbox bool, store *chrome.Store, maxPages int, idleTimeout time.Duration) *browserPool {
	poolOnce.Do(func() {
		pool = &browserPool{}
	})
	_ = maxPages // parameter retained for call-site compatibility; page-level limiting is handled by Pipeline.browserSemaphore (#472)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.browser != nil && !pool.connectedLocked() {
		// The Chromium process behind bp.browser has died since init() ran (OOM,
		// malicious page, Chromium bug) but the pointer is still non-nil, so the
		// old `== nil` check never fired — every subsequent call would hang
		// against a dead CDP connection until the caller's own 30s timeout
		// (issue #464). Relaunch now so the caller gets a live browser instead.
		slog.Warn("browser pool detected dead connection", "phase", "liveness-check", "action", "relaunching", "chromePath", chromePath)
		pool.closeLocked()
	}
	// A downloaded browser moves to its newer copy once no scrape is using it.
	if pool.browser != nil && store.InUse(pool.bin) && pool.activeUses == 0 {
		pool.closeLocked()
	}
	// The launch flags carry the environment's proxy. Scrapes do not depend on
	// them: each browser context names its own route.
	server, bypass := netenv.Default().BrowserProxy()
	proxy := server + " " + bypass
	if pool.browser != nil && proxy != pool.proxy && pool.activeUses == 0 {
		pool.closeLocked()
	}
	if pool.browser == nil {
		pool.proxy = proxy
		pool.init(chromePath, noSandbox, store)
	}
	pool.idleTimeout = idleTimeout
	if pool.browser != nil {
		pool.touchLocked()
	}
	return pool
}

// browserEgress says how a page at rawURL connects: through the filtering proxy
// (via), or, where the machine's proxy wants a sign-in from the browser for
// that site, through that proxy alone (upstream). open is the address to load,
// which differs from rawURL only on a sign-in route asked for its https form.
// When the filtering proxy cannot start, the browser is not used at all.
func browserEgress(allowPrivate bool, rawURL string) (via *egressProxy, upstream, open string, err error) {
	if upstream, open = signInRoute(rawURL); upstream != "" {
		return nil, upstream, open, nil
	}
	via, err = egressFor(egressPolicy{allowPrivate: allowPrivate, listedHosts: listedURL(rawURL)})
	if err != nil {
		slog.Warn("the browser's filtering proxy could not start", "error", err)
		return nil, "", "", err
	}
	return via, "", rawURL, nil
}

// signInProxy is the proxy the browser signs in to for a page at rawURL, or "".
func signInProxy(rawURL string) string {
	proxy, _ := signInRoute(rawURL)
	return proxy
}

// signInRoute is the proxy the browser signs in to for a page at rawURL, or "",
// and the address to open there. The sign-in was asked for this scheme, host
// and port, and the network settings still send the page to that proxy.
func signInRoute(rawURL string) (proxy, open string) {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return "", rawURL
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	proxy = signIns.proxyFor(u.Scheme + "://" + net.JoinHostPort(u.Hostname(), port))
	if proxy == "" && u.Scheme == "http" && u.Port() == "" {
		// A browser moves a site it knows as https-only there by itself, so
		// the sign-in was asked for port 443. The page is opened there too:
		// the settings may send its plain-http address another way.
		if proxy = signIns.proxyFor("https://" + net.JoinHostPort(u.Hostname(), "443")); proxy != "" {
			secure := *u
			secure.Scheme = "https"
			u = &secure
		}
	}
	if proxy == "" || !onSignInRoute(proxy, u) {
		return "", rawURL
	}
	return proxy, u.String()
}

// scopeRoute is where a browser context sends its connections.
type scopeRoute struct {
	via      *egressProxy
	upstream string
}

// newScope opens a browser context: its own cookies and cache, its connections
// through the route's proxy, and no downloads. The returned func disposes of it.
func newScope(browser *rod.Browser, route scopeRoute) (*rod.Browser, func(), error) {
	create := proto.TargetCreateBrowserContext{DisposeOnDetach: true}
	// "<-loopback>" removes Chromium's rule that loopback skips the proxy, so
	// nothing is dialed directly.
	switch {
	case route.via != nil:
		create.ProxyServer, create.ProxyBypassList = route.via.server(), "<-loopback>"
	case route.upstream != "":
		rules, err := signInRules(route.upstream)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to set up the browser's route: %w", err)
		}
		create.ProxyServer, create.ProxyBypassList = rules, "<-loopback>"
	}
	res, err := create.Call(browser.Timeout(livenessCheckTimeout))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create browser context: %w", err)
	}
	scope := browser.Context(browser.GetContext())
	scope.BrowserContextID = res.BrowserContextID
	dispose := func() { _ = scope.Timeout(livenessCheckTimeout).Close() }
	if err := denyDownloads(scope, scope.BrowserContextID); err != nil {
		dispose()
		return nil, nil, fmt.Errorf("failed to block downloads: %w", err)
	}
	return scope, dispose, nil
}

// scopeFor returns the browser context a scrape runs in and a func to call when
// the scrape is done. With own set the scrape gets a context to itself, which
// is destroyed afterwards: a scrape with saved cookies, and every scrape on a
// server with more than one user. Otherwise scrapes on one route share a
// context, and with it warm connections and a cache.
func (bp *browserPool) scopeFor(browser *rod.Browser, route scopeRoute, own bool) (*rod.Browser, func(), error) {
	if own {
		return newScope(browser, route)
	}
	bp.mu.Lock()
	defer bp.mu.Unlock()
	if bp.browser != browser { // replaced meanwhile: do not keep anything
		return newScope(browser, route)
	}
	if scope := bp.scopes[route]; scope != nil {
		return scope, func() {}, nil
	}
	scope, _, err := newScope(browser, route)
	if err != nil {
		return nil, nil, err
	}
	if bp.scopes == nil {
		bp.scopes = map[scopeRoute]*rod.Browser{}
	}
	bp.scopes[route] = scope
	return scope, func() {}, nil
}

// touchLocked (re)arms the idle-close timer from now. A no-op while the pool
// is in active use (bp.activeUses > 0) — acquire()/release() bracket that
// window so the timer can never fire mid-operation. Caller must hold bp.mu.
func (bp *browserPool) touchLocked() {
	if bp.idleTimer != nil {
		bp.idleTimer.Stop()
		bp.idleTimer = nil
	}
	if bp.idleTimeout <= 0 || bp.activeUses > 0 {
		return
	}
	// Capture idleTimeout under the lock rather than reading bp.idleTimeout
	// from the callback goroutine, which runs without bp.mu held.
	timeout := bp.idleTimeout
	var timer *time.Timer
	timer = time.AfterFunc(timeout, func() {
		bp.mu.Lock()
		defer bp.mu.Unlock()
		// A later touchLocked/acquire call may have replaced this timer (or
		// put the pool back in active use) between it firing and this
		// goroutine acquiring bp.mu — in that case this fire is stale.
		if bp.idleTimer != timer || bp.activeUses > 0 {
			return
		}
		bp.idleTimer = nil
		slog.Info("browser pool idle timeout reached, closing", "idleTimeout", timeout)
		bp.closeLocked()
	})
	bp.idleTimer = timer
}

// acquire marks the pool as actively in use, disarming the idle-close timer
// so a long-running scrape can never have its browser closed out from under
// it. Pairs with release(), which re-arms the timer once the last active use
// ends. Returns the current *rod.Browser (nil if unavailable).
func (bp *browserPool) acquire() *rod.Browser {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	bp.activeUses++
	if bp.idleTimer != nil {
		bp.idleTimer.Stop()
		bp.idleTimer = nil
	}
	return bp.browser
}

// release ends one active use started by acquire(). Once the last active use
// ends, the idle-close timer is (re)armed starting now.
func (bp *browserPool) release() {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	if bp.activeUses > 0 {
		bp.activeUses--
	}
	if bp.activeUses == 0 {
		bp.touchLocked()
	}
}

// livenessCheckTimeout bounds only the CDP round-trip used to detect a dead
// browser connection (issue #464) — short enough that the probe itself
// resolves quickly, long enough that a briefly slow-but-alive browser is not
// misdiagnosed as dead. It does NOT bound the full recovery path: the
// getBrowserPool/init() relaunch that follows a detected-dead connection has
// no deadline and can exceed the 30s scrapeBrowser budget on a cold or slow
// host.
const livenessCheckTimeout = 2 * time.Second

// connectedLocked reports whether bp.browser's CDP connection is still alive
// by making a lightweight, bounded-timeout round-trip call (Browser.getVersion)
// to the Chromium process. go-rod has no dedicated IsConnected() method; a
// bounded protocol call is the standard liveness probe for a possibly-dead
// connection — a genuinely dead websocket surfaces the error near-instantly
// (the read loop's error path notifies all pending calls), while a merely
// slow-but-alive browser has up to livenessCheckTimeout to respond.
// Caller must hold bp.mu.
func (bp *browserPool) connectedLocked() bool {
	if bp.browser == nil {
		return false
	}
	_, err := bp.browser.Timeout(livenessCheckTimeout).Version()
	return err == nil
}

func (bp *browserPool) init(chromePath string, noSandbox bool, store *chrome.Store) {
	bp.initErr = nil
	// Bounded by the probe's own timeout: a relaunch must not be cut short by
	// one caller's deadline, since every later caller shares this browser.
	engine, err := chrome.Select(context.Background(), chromePath, noSandbox, store)
	if err != nil {
		bp.initErr = fmt.Errorf("chrome launch failed: %w", err)
		slog.Warn("browser pool init failed", "phase", "select", "error", err, "chromePath", chromePath)
		return
	}
	// --headless=new (Chrome 112+): better GPU-pipeline parity with headed Chrome.
	l := launcher.New().Bin(engine.Bin).HeadlessNew(true).
		Set("disable-gpu").
		Set("disable-dev-shm-usage").
		Set("accept-lang", "en-US,en").
		Set("no-first-run").
		// Delete the two automation-signal flags that go-rod's launcher.New() adds
		// unconditionally and that bot-wall systems detect before any JS runs.
		//
		// --enable-automation is the critical one: Blink reads it at startup to set
		// navigator.webdriver=true at the C++ layer and show the automation infobar,
		// BEFORE go-rod/stealth's JS patch ("delete Object.getPrototypeOf(navigator)
		// .webdriver") can suppress it. go-rod's own NewAppMode() calls this same
		// Delete("enable-automation") for exactly this reason.
		//
		// --metrics-recording-only is a Chrome internal test-harness flag with no
		// legitimate use in content extraction — its presence in navigator-exposed
		// state is a detectable fingerprint.
		//
		// Other go-rod defaults (disable-background-networking, disable-sync, etc.)
		// are retained because they are operational and removing them can cause
		// Chrome to hang during startup on some hosts.
		Delete("enable-automation").
		Delete("metrics-recording-only").
		// Defense-in-depth: suppresses AutomationControlled at the Blink feature
		// flag level. Redundant after deleting enable-automation (Blink will not
		// set the property), but harmless as a second layer.
		Set("disable-blink-features", "AutomationControlled").
		// A popup or a shared worker would make requests no page guard sees.
		Delete("disable-popup-blocking").
		Set("disable-shared-workers").
		// WebRTC would send UDP to any address a page names, around the proxy.
		// Chromium builds differ in which of the two switch names they read.
		Set("webrtc-ip-handling-policy", "disable_non_proxied_udp").
		Set("force-webrtc-ip-handling-policy", "disable_non_proxied_udp").
		// QUIC is UDP too, and would skip the proxy.
		Set("disable-quic")
	// The browser reports its real version and operating system, to pages and to
	// their workers alike, and runs sandboxed where the system allows it.
	l = engine.Apply(l, true)
	// Preloads (speculation rules) are requests of the browser's own, which no
	// page guard sees.
	if l, err = chrome.NoPreloading(l, l.Get(flags.UserDataDir)); err != nil {
		bp.initErr = fmt.Errorf("chrome launch failed: %w", err)
		slog.Warn("browser pool init failed", "phase", "settings", "error", err)
		return
	}

	controlURL, err := l.Launch()
	if err != nil {
		bp.initErr = fmt.Errorf("chrome launch failed: %w", err)
		slog.Warn("browser pool init failed", "phase", "launch", "error", err, "chromePath", chromePath)
		return
	}

	// Without NoDefaultDevice go-rod emulates a 2023 Chrome on a Mac.
	browser := rod.New().ControlURL(controlURL).NoDefaultDevice()
	if err := browser.Connect(); err != nil {
		bp.initErr = fmt.Errorf("chrome connect failed: %w", err)
		slog.Warn("browser pool init failed", "phase", "connect", "error", err)
		l.Kill()
		return
	}
	if err := denyDownloads(browser, ""); err != nil {
		bp.initErr = fmt.Errorf("chrome download block failed: %w", err)
		slog.Warn("browser pool init failed", "phase", "deny-downloads", "error", err)
		_ = browser.Timeout(livenessCheckTimeout).Close()
		l.Kill()
		return
	}

	bp.browser = browser
	bp.launcher = l
	bp.bin = engine.Bin
}

// denyDownloads stops Chromium from saving files. In the default context, a URL
// that serves a document or an attachment is otherwise written to the host's
// download folder, once per visit and with no size limit. The setting is per
// browser context: ctxID "" covers the default context. Incognito contexts
// already deny downloads in current Chromium; the call makes that explicit
// instead of relying on a browser default. The call is bounded by
// livenessCheckTimeout, so a stalled browser cannot hold pool.mu or a slot.
func denyDownloads(b *rod.Browser, ctxID proto.BrowserBrowserContextID) error {
	return proto.BrowserSetDownloadBehavior{
		Behavior:         proto.BrowserSetDownloadBehaviorBehaviorDeny,
		BrowserContextID: ctxID,
	}.Call(b.Timeout(livenessCheckTimeout))
}

func (bp *browserPool) close() {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	bp.closeLocked()
}

// closeLocked is the body of close(), factored out so getBrowserPool's
// liveness-check-then-relaunch path (issue #464) can tear down a dead
// browser without releasing and re-acquiring bp.mu (which would let another
// caller race in between). Caller must hold bp.mu.
func (bp *browserPool) closeLocked() {
	if bp.idleTimer != nil {
		bp.idleTimer.Stop()
		bp.idleTimer = nil
	}
	if bp.browser != nil {
		// Bound this CDP round-trip (issue #464): closeLocked() is now also
		// reached when the browser is already known-dead (liveness check
		// failed in getBrowserPool), in which case an un-timed-out Close()
		// call would itself hang forever — Browser.Close() has no deadline by
		// default (b.ctx defaults to context.Background()). A dead connection
		// still returns near-instantly via the read loop's error path; this
		// timeout only guards the case where it doesn't.
		_ = bp.browser.Timeout(livenessCheckTimeout).Close()
		bp.browser = nil
		bp.scopes = nil
	}
	if bp.launcher != nil {
		bp.launcher.Kill()
		// Cleanup blocks until the killed process's Wait() goroutine observes
		// exit, then removes UserDataDir (cached cookies/page content) from
		// disk (issue #393, SOC 2 confidentiality: no retention beyond the
		// browser's own lifetime). Kill() already sleeps 1s waiting for
		// children to be ready to receive the signal, so this adds no new
		// unbounded wait — the process is already dying by the time we get here.
		bp.launcher.Cleanup()
		bp.launcher = nil
	}
}

func (p *Pipeline) scrapeBrowser(ctx context.Context, url string, maxLength int, raw bool) (*ScrapeResult, error) {
	if !listedURL(url) {
		ctx = withoutPrivateHosts(ctx)
	}
	via, upstream, open, err := browserEgress(p.config.AllowPrivateIPs, url)
	if err != nil {
		return nil, browserError(url, err, "the browser's filtering proxy could not start")
	}
	result, err := p.scrapeBrowserOnce(ctx, open, maxLength, raw, scopeRoute{via, upstream})
	// The page that found out the machine's proxy wants a sign-in only the
	// browser can do gets its second try with the browser signing in itself.
	// Only a sign-in asked for this page's own host counts: one met on the way
	// to another site would let any page pick that route.
	if err != nil && via != nil && ctx.Err() == nil {
		if upstream, open = signInRoute(url); upstream != "" {
			result, err = p.scrapeBrowserOnce(ctx, open, maxLength, raw, scopeRoute{upstream: upstream})
		}
	}
	if result != nil {
		result.URL = url // the address that was asked for, whichever was opened
	}
	return result, err
}

func (p *Pipeline) scrapeBrowserOnce(ctx context.Context, url string, maxLength int, raw bool, route scopeRoute) (*ScrapeResult, error) {
	// Defensive: callers gate on browserEnabled(), but never let the "disabled"
	// sentinel reach the browser pool as if it were a real binary path.
	if p.config.ChromePath == chromeDisabled {
		return nil, browserError(url, nil, "browser tier disabled (CHROME_PATH=disabled)")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// Before the browser: a refused address should not cost a browser start.
	if err := validateURLHost(ctx, url, p.config.AllowPrivateIPs); err != nil {
		if errors.Is(err, ErrSSRFBlocked) {
			return nil, ssrfRefusal(url)
		}
		return nil, networkError(url, "browser", err)
	}

	bp := getBrowserPool(p.config.ChromePath, p.config.ChromeNoSandbox, p.config.BrowserStore, p.config.MaxBrowserConcurrency, p.config.BrowserIdleTimeout)
	browser := bp.acquire()
	defer bp.release()

	if browser == nil {
		msg := "browser not available (chrome not found)"
		if bp.initErr != nil {
			msg = bp.initErr.Error()
		}
		return nil, browserError(url, bp.initErr, msg)
	}

	// A vault-backed scrape (issue #241) gets a context of its own, disposed on
	// every exit path, so its cookies never reach another scrape.
	cookies := cookiesFrom(ctx)
	scope, done, err := bp.scopeFor(browser, route, len(cookies) > 0 || p.config.IsolateBrowserScrapes)
	if err != nil {
		return nil, err
	}
	defer done()
	if len(cookies) > 0 {
		if err := scope.SetCookies(toCDPCookies(cookies, time.Now())); err != nil {
			return nil, fmt.Errorf("failed to set cookies: %w", err)
		}
	}

	page, err := stealth.Page(scope)
	if err != nil {
		return nil, fmt.Errorf("failed to create stealth page: %w", err)
	}
	defer page.Close()

	page = page.Context(ctx)

	guard, err := p.guardPage(ctx, page, route)
	if err != nil {
		return nil, err
	}
	defer guard.close()

	if err := page.SetViewport(&proto.EmulationSetDeviceMetricsOverride{
		Width:  1920,
		Height: 1080,
	}); err != nil {
		return nil, err
	}

	// CDP timezone emulation: a UTC system timezone on a US-geolocated IP is a
	// detectable mismatch used by Cloudflare Turnstile and PerimeterX. Pinning to
	// America/New_York (most common US timezone by population) is consistent with
	// the en-US language above. Non-fatal: older Chromium builds may not support it.
	if err := (proto.EmulationSetTimezoneOverride{
		TimezoneID: "America/New_York",
	}).Call(page); err != nil {
		slog.Warn("browser timezone override failed", "url", url, "error", err)
	}

	// Subscribe to the CDP events proving the main document's HTTP status
	// before triggering navigation — CDP events are asynchronous, so a
	// subscription started after Navigate() can race and miss them. Track
	// every Document-type response for this page's top-level frame (a
	// redirect chain fires responseReceived once per hop, all with the SAME
	// FrameID) and keep only the LAST one — the final response once redirects
	// settle. Stop once PageFrameNavigated confirms the frame's navigation
	// committed, mirroring the same pattern Page.Reload() already uses to
	// detect navigation completion.
	var mainStatus int
	var mainURL string
	var gotMainStatus bool
	waitNav := page.EachEvent(
		func(e *proto.NetworkResponseReceived) bool {
			if e.Type == proto.NetworkResourceTypeDocument && e.FrameID == page.FrameID && e.Response != nil {
				mainStatus = e.Response.Status
				mainURL = e.Response.URL
				gotMainStatus = true
			}
			return false
		},
		func(e *proto.PageFrameNavigated) bool {
			return e.Frame.ID == page.FrameID
		},
	)

	err = page.Navigate(url)
	if guard.refusedPage(err) {
		return nil, guard.refusal(url)
	}
	if err != nil {
		return nil, networkError(url, "browser", fmt.Errorf("navigation failed: %w", err))
	}
	waitNav()

	// A genuine HTTP 4xx/5xx on the main document (e.g. a dead DOI-resolver
	// landing page) must be reported as a definite scrape failure — the three
	// HTTP-based tiers already do this via classifyHTTPStatus (markdown.go,
	// html.go, stealth.go). Unlike them, CDP navigation never surfaces a
	// status code through page.Navigate()'s own return value, so without this
	// check a 404's "Page Not Found" HTML was silently returned as if it were
	// real content (issue #432). gotMainStatus can be false when the main
	// document's responseReceived event never fired (rare CDP timing edge) —
	// in that case there is no signal either way, so extraction proceeds as
	// before rather than guessing.
	// The one exception is an app that answers 404 and then draws the page
	// (appshell.go). The drawn page is checked again below.
	appNotFound, shellWords := false, 0
	if gotMainStatus && mainStatus >= 400 {
		if mainStatus == http.StatusNotFound {
			shellWords, appNotFound = p.servedAppShell(ctx, mainURL)
		}
		if !appNotFound {
			return nil, classifyHTTPStatus(mainStatus, url, "browser")
		}
	}

	// Wait for the page to reach a stable DOM state. SPAs need longer — they
	// hydrate after the initial HTML load.
	//
	// WaitLoad and WaitStable can both block indefinitely on pages with persistent
	// background polling (e.g. Frontify's React SPA keeps WebSocket connections
	// open). We guard each phase with a timeout sub-context so the 30s outer
	// deadline is not consumed waiting for an idle state that never arrives.
	waitTime := 1500 * time.Millisecond
	if isSPADomain(url) {
		waitTime = 3 * time.Second
	}

	// Phase 1: wait for window.onload (capped at waitTime).
	loadCtx, loadCancel := context.WithTimeout(ctx, waitTime)
	_ = page.Context(loadCtx).WaitLoad()
	loadCancel()

	// Phase 2: wait for the DOM to stabilise after React/Vue hydration (capped
	// at waitTime to prevent infinite hang on pages with persistent network
	// activity). Ignore any deadline error — extract whatever the page has.
	stableCtx, stableCancel := context.WithTimeout(ctx, waitTime)
	_ = page.Context(stableCtx).WaitStable(waitTime / 3)
	stableCancel()

	// Extract content via JavaScript
	content, err := extractPageContent(page)
	if err != nil {
		return nil, err
	}

	// Eval, not page.Element("title"): Element waits for a missing node until the
	// context ends.
	// A script may have moved the page somewhere blocked since it loaded.
	if guard.refusedPage(nil) {
		return nil, guard.refusal(url)
	}
	var title string
	if v, err := page.Eval(`() => document.title`); err == nil {
		title = strings.TrimSpace(v.Value.Str())
	}

	if appNotFound && (len(content) < 100 || !appDrewPage(shellWords, title, content)) {
		return nil, classifyHTTPStatus(http.StatusNotFound, url, "browser")
	}
	if len(content) < 100 {
		return nil, nil
	}

	truncated := false
	if len(content) > maxLength {
		// F19: back up to the start of a valid UTF-8 rune so we never slice mid-sequence.
		// json.Marshal would silently replace broken sequences with U+FFFD otherwise.
		for maxLength > 0 && !utf8.RuneStart(content[maxLength]) {
			maxLength--
		}
		content = content[:maxLength]
		truncated = true
	}

	res := &ScrapeResult{
		URL:         url,
		Content:     content,
		ContentType: "html",
		Title:       title,
		Truncated:   truncated,
	}
	if appNotFound {
		res.HTTPStatus = http.StatusNotFound
	}

	// Raw mode's "unfiltered" bytes for this tier are the rendered DOM
	// (page.HTML(), post-JS-execution) rather than the JS-extracted text in
	// Content — there is no pre-render HTTP body to fall back to once the
	// browser tier ran. Best-effort only: a failure here just leaves rawBody
	// empty, and ScrapeRaw falls back to Content in that case.
	if raw {
		if html, herr := page.HTML(); herr == nil {
			if len(html) > maxLength {
				html = truncateBytes(html, maxLength)
				res.rawTruncated = true
			}
			res.rawBody = html
			res.rawContentType = "text/html; charset=utf-8"
		}
	}

	return res, nil
}

// validateURLHost applies validateTarget to rawURL's host.
func validateURLHost(ctx context.Context, rawURL string, allowPrivate bool) error {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return err
	}
	return validateURLTarget(ctx, u, allowPrivate)
}

// servedAppShell requests the page again and reports whether the answer is an
// empty app shell, and how many words it holds. The browser's own copy is gone
// once a script in it moves to another address, so reading that one races.
func (p *Pipeline) servedAppShell(ctx context.Context, url string) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, false
	}
	// The headers the HTML tier sends: some servers refuse or answer otherwise
	// to a client that does not ask for a page.
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; web-researcher-mcp/1.0)")
	req.Header.Set("Accept-Language", "en-US,en;q=0.5")
	client, err := clientWithCookies(ctx, p.client)
	if err != nil {
		return 0, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		return 0, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(p.config.MaxHTMLBytes)))
	if err != nil {
		return 0, false
	}
	return isAppShell(string(body))
}

func extractPageContent(page *rod.Page) (string, error) {
	// page.Eval() wraps the JS as (fn).apply(this, []), so this must be a
	// function expression — NOT an IIFE. Passing an IIFE returns a string, and
	// string.apply() throws TypeError.
	js := `() => {
		// Read-only extraction — never mutate the live DOM (React fiber reconciliation
		// throws TypeError if you remove nodes it owns).
		// safeText: innerText can throw on SVG/custom elements; textContent is safe.
		function safeText(el) {
			if (!el) return '';
			try { return (el.innerText || el.textContent || '').trim(); }
			catch(e) { try { return (el.textContent || '').trim(); } catch(e2) { return ''; } }
		}

		try {
			// Selector priority: semantic containers first, then SPA roots (#app/#root),
			// then brand-portal class patterns last.
			//
			// IMPORTANT: #app/#root must precede [class*="brand-"] / [class*="portal-"]
			// AND the native main element. Brand portal SPAs (e.g. Corebook.io at
			// brand.kaltura.com) render content inside #app/#root; the <main> element is
			// the outermost layout shell including sidebars. Placing main after the SPA
			// mounts ensures React-rendered color swatches are preferred over
			// navigation-heavy outer containers.
			const selectors = [
				'article', '[role="main"]',
				'#app', '#root',
				'main',
				'[class*="BrandPage"]', '[class*="Guideline"]', '[class*="Library"]',
				'[class*="brand-"]', '[class*="portal-"]',
				'.post-content', '.article-content', '.entry-content',
				'#content', '.content',
			];
			for (const sel of selectors) {
				try {
					const el = document.querySelector(sel);
					if (el) { const t = safeText(el); if (t.length > 200) return t; }
				} catch(e) {}
			}
			// Full-body fallback.
			return safeText(document.body || document.documentElement);
		} catch(e) {
			try { return (document.body || document.documentElement || {}).textContent || ''; }
			catch(e2) { return ''; }
		}
	}`

	result, err := page.Eval(js)
	if err != nil {
		return "", fmt.Errorf("content extraction failed: %w", err)
	}

	return result.Value.Str(), nil
}

// extractPageLinks returns absolute URLs of all rendered <a href> elements.
// Relative hrefs (bare paths, ./relative, ../parent, and root-relative /paths)
// are all resolved against the page's current URL via the URL constructor.
func extractPageLinks(page *rod.Page) ([]string, error) {
	js := `() => {
		try {
			const seen = new Set();
			const out = [];
			document.querySelectorAll('a[href]').forEach(a => {
				try {
					let href = a.getAttribute('href') || '';
					if (!href || href.startsWith('#') || href.startsWith('javascript:') || href.startsWith('mailto:')) return;
					// F17: resolve all relative forms (bare path, ./, ../, root-relative)
					// against the current page URL in one expression.
					try { href = new URL(href, window.location.href).href; } catch(e) { return; }
					if (!href.startsWith('http')) return;
					if (!seen.has(href)) { seen.add(href); out.push(href); }
				} catch(e) {}
			});
			return out.join('\n');
		} catch(e) { return ''; }
	}`
	result, err := page.Eval(js)
	if err != nil {
		return nil, fmt.Errorf("link extraction failed: %w", err)
	}
	raw := strings.TrimSpace(result.Value.Str())
	if raw == "" {
		return nil, nil
	}
	return strings.Split(raw, "\n"), nil
}

func closeBrowserPool() {
	if pool != nil {
		pool.close()
	}
}
