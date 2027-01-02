package scraper

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

// noServiceWorkers stops a page from registering a worker that would make
// requests outside the page's guard. Shared workers are off by launch flag.
const noServiceWorkers = `if (window.ServiceWorkerContainer) {
	ServiceWorkerContainer.prototype.register = () => Promise.reject(new Error('service workers are disabled'));
}`

// passServiceWorkers makes the loads of a page or frame pass by a service
// worker that is already registered, so it is not started for them. It is for
// the route where the browser signs in to the machine's proxy by itself: a
// worker there makes requests that are not paused with its page's, and one a
// saved profile holds starts before it can be held.
func passServiceWorkers(s proto.Client) error {
	if err := (proto.NetworkEnable{}).Call(s); err != nil {
		return err
	}
	return proto.NetworkSetBypassServiceWorker{Bypass: true}.Call(s)
}

// noPeerConnections takes WebRTC away from a document. Where the browser
// signs in to the machine's proxy by itself, a TURN server a page names would
// be dialed through that proxy without a check: Chromium does not pause such
// connections. Workers have no WebRTC.
const noPeerConnections = `delete window.RTCPeerConnection; delete window.webkitRTCPeerConnection;`

// pageGuard applies the SSRF rules to a page's requests before Chromium sends
// them, and keeps its documents on the allowlist. Behind the filtering proxy
// (egress.go) it looks at documents only, to say why a page was refused; the
// proxy checks every connection at dial time. Where the browser signs in to the
// machine's proxy by itself, every request is checked here.
type pageGuard struct {
	page    *rod.Page
	stop    func()
	refused atomic.Bool // a document was blocked, in any frame
	offList atomic.Bool // ... because it is not on the allowlist
	broken  atomic.Bool // the page was ended: one of its frames could not be guarded
	// failed is why a document's host could not be checked, such as a DNS
	// failure: a fault of the address, not a refusal.
	failed atomic.Pointer[error]
}

// errOffRoute is the failure of a page that moved to an address the browser's
// one proxy is not the route for.
var errOffRoute = errors.New("the page moved to an address that the network settings send another way")

func (p *Pipeline) guardPage(ctx context.Context, page *rod.Page, route scopeRoute) (*pageGuard, error) {
	if _, err := page.EvalOnNewDocument(noServiceWorkers); err != nil {
		return nil, fmt.Errorf("failed to guard requests: %w", err)
	}
	if route.via == nil {
		if _, err := page.EvalOnNewDocument(noPeerConnections); err != nil {
			return nil, fmt.Errorf("failed to guard requests: %w", err)
		}
		if err := passServiceWorkers(page); err != nil {
			return nil, fmt.Errorf("failed to guard requests: %w", err)
		}
	}
	g := &pageGuard{page: page}
	var seen sync.Map // host and route -> error
	check := func(u *url.URL) error {
		// A verdict holds for the route it was made for: a name only the
		// proxy resolves is fine through the proxy and unknown without it.
		key := routeOf(u)
		if v, ok := seen.Load(key); ok {
			err, _ := v.(error)
			return err
		}
		// Not ctx: the page is still guarded while it closes, after ctx ends.
		lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := key.check(lookup, p.config.AllowPrivateIPs)
		seen.Store(key, err)
		return err
	}
	// A page that starts on a listed host may reach listed hosts as long as it
	// lives. A public document loaded into it would have that reach too, so
	// none is: not as a frame, and not as the page itself.
	inward := !p.config.AllowPrivateIPs && privateHostsOpenTo(ctx)
	allow := func(u *url.URL, document bool) bool {
		if u == nil {
			return false
		}
		switch u.Scheme {
		case "data", "blob", "about": // no network
			return true
		}
		if document && !p.isDomainAllowed(u.String()) {
			g.offList.Store(true)
			g.refused.Store(true)
			return false
		}
		if document && inward && !isPrivateHost(u.Hostname()) {
			g.refused.Store(true)
			return false
		}
		err := check(u)
		if err == nil && route.via == nil && !onSignInRoute(route.upstream, u) {
			err = errOffRoute
		}
		if err != nil {
			if document {
				if !errors.Is(err, ErrSSRFBlocked) {
					g.failed.Store(&err)
				}
				g.refused.Store(true)
			}
			return false
		}
		return true
	}
	stop, err := interceptRequests(page, route.via, allow)
	if err != nil {
		return nil, fmt.Errorf("failed to guard requests: %w", err)
	}
	stopFrames, err := guardChildTargets(page, route.via == nil, allow, func() {
		if g.broken.CompareAndSwap(false, true) {
			_ = page.Context(context.Background()).Timeout(livenessCheckTimeout).Navigate("about:blank")
		}
	})
	if err != nil {
		stop()
		return nil, fmt.Errorf("failed to guard requests: %w", err)
	}
	g.stop = func() { stopFrames(); stop() }
	return g, nil
}

// onSignInRoute reports whether the machine's network settings send u to
// proxy, the one the browser signs in to. There the browser has no other
// route, so a request the settings send elsewhere (NO_PROXY, a PAC rule) is
// not made.
func onSignInRoute(proxy string, u *url.URL) bool {
	return netenv.Default().RoutesThrough(u, proxy)
}

// refusedPage reports whether the page itself, not just a frame in it, was sent
// somewhere blocked. navErr is the navigation's error, if any.
func (g *pageGuard) refusedPage(navErr error) bool {
	if g.broken.Load() {
		return true
	}
	if !g.refused.Load() {
		return false
	}
	if navErr != nil {
		return true
	}
	// The page's own view: the browser still reports the blocked address.
	at, err := g.page.Timeout(livenessCheckTimeout).Eval(`() => location.href`)
	return err != nil || strings.HasPrefix(at.Value.Str(), "chrome-error:")
}

// refusal is the error for a page that refusedPage reported.
func (g *pageGuard) refusal(url string) *ScrapeError {
	if g.broken.Load() {
		return unguardedError(url)
	}
	if g.offList.Load() {
		return offListError(url, "browser")
	}
	if err := g.failed.Load(); err != nil {
		return networkError(url, "browser", *err)
	}
	return ssrfRefusal(url)
}

// close leaves the document and closes the page while requests are still
// checked, so nothing it sends on the way out goes unseen.
func (g *pageGuard) close() {
	leavePage(g.page)
	g.stop()
}

// leavePage leaves the document and closes the page, each with its own time
// limit: a slow first step must not keep the page open.
func leavePage(page *rod.Page) {
	page = page.Context(context.Background())
	_ = page.Timeout(livenessCheckTimeout).Navigate("about:blank")
	_ = page.Timeout(livenessCheckTimeout).Close()
}

// unguardedError is the error for a page that was ended because one of its
// frames could not be given its request checks.
func unguardedError(url string) *ScrapeError {
	return browserError(url, nil, "the page was not read: its requests could not all be checked")
}

// ssrfRefusal is the error for a browser request the SSRF rules blocked.
func ssrfRefusal(url string) *ScrapeError {
	return validationError(url, "browser", ErrSSRFBlocked, ErrSSRFBlocked.Error())
}
