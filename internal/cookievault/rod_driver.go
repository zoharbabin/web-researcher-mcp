package cookievault

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/go-rod/rod/lib/proto"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
)

// RodDriver is the production Driver: a visible Chromium driven by go-rod.
// Construction launches nothing; the browser starts in Open.
type RodDriver struct {
	chromePath string
	headless   bool // tests only; production login must be visible
	noSandbox  bool
	store      *chrome.Store
}

// NewRodDriver returns a headed Driver. An empty chromePath uses the
// browser already installed on the machine (Chrome first), so the user signs
// in with the browser they know.
func NewRodDriver(chromePath string) *RodDriver {
	return &RodDriver{chromePath: chromePath}
}

// WithNoSandbox runs the login and verification browsers without Chrome's
// sandbox, for containers that cannot run it (CHROME_NO_SANDBOX).
func (d *RodDriver) WithNoSandbox(v bool) *RodDriver {
	d.noSandbox = v
	return d
}

// WithStore lets a machine with no browser use a downloaded copy of Chrome.
func (d *RodDriver) WithStore(s *chrome.Store) *RodDriver {
	d.store = s
	return d
}

// BrowserBin returns the browser binary this driver launches, or "" when there
// is none yet.
func (d *RodDriver) BrowserBin() string { return ResolveBrowser(d.chromePath, d.store) }

func (d *RodDriver) launch(profileDir string, headless bool) BrowserLaunch {
	return BrowserLaunch{Bin: d.BrowserBin(), Dir: profileDir, Headless: headless, NoSandbox: d.noSandbox || d.headless}
}

// Open launches Chromium on profileDir and navigates to loginURL.
func (d *RodDriver) Open(ctx context.Context, loginURL, profileDir string) (Session, error) {
	// The user is waiting for a window, so download now rather than later.
	if d.store != nil && d.BrowserBin() == "" {
		if err := d.store.Update(ctx); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBrowserLaunch, err)
		}
	}
	pb, err := LaunchBrowser(d.launch(profileDir, d.headless))
	if err != nil {
		return nil, err
	}
	s := &rodSession{pb: pb, done: make(chan struct{})}
	if _, err := pb.Browser.Context(ctx).Page(proto.TargetCreateTarget{URL: loginURL}); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("open login page: %w", err)
	}
	go s.watch()
	return s, nil
}

// ReadCookies opens profileDir headless, returns every cookie it holds, and
// shuts the browser down cleanly. It shows what a later headless scrape sees.
func (d *RodDriver) ReadCookies(ctx context.Context, profileDir string) ([]Cookie, error) {
	pb, err := LaunchBrowser(d.launch(profileDir, true))
	if err != nil {
		return nil, err
	}
	defer pb.Shutdown()
	raw, err := pb.Browser.Context(ctx).GetCookies()
	if err != nil {
		return nil, err
	}
	return fromRodCookies(raw), nil
}

type rodSession struct {
	pb   *ProfileBrowser
	done chan struct{}
	once sync.Once
}

// watch closes done when the last window is gone or Chromium has exited.
func (s *rodSession) watch() {
	t := time.NewTicker(300 * time.Millisecond)
	defer t.Stop()
	for range t.C {
		pages, err := s.pb.Browser.Pages()
		if err != nil || len(pages) == 0 {
			s.finish()
			return
		}
	}
}

func (s *rodSession) finish() { s.once.Do(func() { close(s.done) }) }

func (s *rodSession) Done() <-chan struct{} { return s.done }

func (s *rodSession) Cookies(ctx context.Context) ([]Cookie, error) {
	raw, err := s.pb.Browser.Context(ctx).GetCookies()
	if err != nil {
		return nil, err
	}
	return fromRodCookies(raw), nil
}

// pageTextMax caps what PageText reads. Block pages are short.
const pageTextMax = 4096

// pageTextJS returns the page's visible text. A challenge page (DataDome on
// WSJ) is an empty shell around one frame, so with no text it returns the frame
// URLs instead. The frame itself is a separate process rod cannot read.
const pageTextJS = `() => {
	const text = (document.body ? document.body.innerText : "").trim();
	if (text) return text.slice(0, %d);
	return [...document.querySelectorAll("iframe")].map(f => f.src).join("\n").slice(0, %d);
}`

// PageText returns the first pageTextMax characters of the first page's text,
// or its frame URLs when it has no text.
func (s *rodSession) PageText(ctx context.Context) (string, error) {
	pages, err := s.pb.Browser.Context(ctx).Pages()
	if err != nil || len(pages) == 0 {
		return "", err
	}
	res, err := pages[0].Eval(fmt.Sprintf(pageTextJS, pageTextMax, pageTextMax))
	if err != nil {
		return "", err
	}
	return res.Value.Str(), nil
}

// Close shuts the browser down cleanly and waits for it to exit, so the profile
// is fully written. It leaves the profile dir to the caller.
func (s *rodSession) Close() error {
	s.finish()
	s.pb.Shutdown()
	return nil
}
