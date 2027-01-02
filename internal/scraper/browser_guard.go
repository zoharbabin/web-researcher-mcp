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
)

// noServiceWorkers stops a page from registering a worker that would make
// requests outside the page's guard. Shared workers are off by launch flag.
const noServiceWorkers = `if (window.ServiceWorkerContainer) {
	ServiceWorkerContainer.prototype.register = () => Promise.reject(new Error('service workers are disabled'));
}`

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
	left    atomic.Bool // the page was ended for a WebSocket to a blocked host
	// failed is why a document's host could not be checked, such as a DNS
	// failure: a fault of the address, not a refusal.
	failed atomic.Pointer[error]
}

func (p *Pipeline) guardPage(ctx context.Context, page *rod.Page, via *egressProxy) (*pageGuard, error) {
	if _, err := page.EvalOnNewDocument(noServiceWorkers); err != nil {
		return nil, fmt.Errorf("failed to guard requests: %w", err)
	}
	g := &pageGuard{page: page}
	var seen sync.Map // host -> error
	check := func(host string) error {
		if v, ok := seen.Load(host); ok {
			err, _ := v.(error)
			return err
		}
		// Not ctx: the page is still guarded while it closes, after ctx ends.
		lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err := validateTarget(lookup, host, p.config.AllowPrivateIPs)
		seen.Store(host, err)
		return err
	}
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
		if err := check(u.Hostname()); err != nil {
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
	stop, err := interceptRequests(page, via, allow)
	if err != nil {
		return nil, fmt.Errorf("failed to guard requests: %w", err)
	}
	g.stop = stop
	if via == nil {
		stopWatch, err := guardWithoutFilter(page, &g.left, allow, func(host string) bool {
			return errors.Is(check(host), ErrSSRFBlocked)
		})
		if err != nil {
			stop()
			return nil, fmt.Errorf("failed to guard requests: %w", err)
		}
		g.stop = func() { stopWatch(); stop() }
	}
	return g, nil
}

// guardWithoutFilter is the rest of the guard for a page that no filtering
// proxy stands behind, because the browser signs in to the machine's proxy by
// itself. It ends the page when the page, a worker or a frame in another
// process opens a WebSocket to a host that blocked reports: a WebSocket is not
// paused like other requests. Requests from workers and such frames get the
// allow check. The returned func stops it.
func guardWithoutFilter(page *rod.Page, left *atomic.Bool, allow func(u *url.URL, document bool) bool, blocked func(host string) bool) (stop func(), err error) {
	socket := func(rawURL string) {
		u, err := url.Parse(rawURL)
		if (err != nil || blocked(u.Hostname())) && left.CompareAndSwap(false, true) {
			_ = page.Context(context.Background()).Timeout(livenessCheckTimeout).Navigate("about:blank")
		}
	}
	stopChildren, err := guardChildTargets(page, allow, socket)
	if err != nil {
		return nil, err
	}
	watch, cancel := context.WithCancel(context.Background())
	wait := page.Context(watch).EachEvent(func(e *proto.NetworkWebSocketCreated) {
		go socket(e.URL) // off the event loop: the check may look the name up
	})
	go wait()
	return func() { cancel(); stopChildren() }, nil
}

// refusedPage reports whether the page itself, not just a frame in it, was sent
// somewhere blocked. navErr is the navigation's error, if any.
func (g *pageGuard) refusedPage(navErr error) bool {
	if g.left.Load() {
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
	page := g.page.Context(context.Background()).Timeout(livenessCheckTimeout)
	_ = page.Navigate("about:blank")
	_ = page.Close()
	g.stop()
}

// ssrfRefusal is the error for a browser request the SSRF rules blocked.
func ssrfRefusal(url string) *ScrapeError {
	return validationError(url, "browser", ErrSSRFBlocked, ErrSSRFBlocked.Error())
}
