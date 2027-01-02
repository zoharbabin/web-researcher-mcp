// Package chrome picks the browser that renders pages and finds out how it can
// run on this machine. The scraper tier and the saved-login browsers share it,
// so both report the same identity and follow the same sandbox rules.
package chrome

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// ErrNoBrowser means this machine has no browser to render pages with.
var ErrNoBrowser = errors.New("chrome: no browser found")

// ErrDownloading means there is no usable browser yet but one is on its way, so
// a failure it caused should not be remembered.
var ErrDownloading = errors.New("chrome: a copy of Chrome is downloading, try again in a minute")

// probeTimeout bounds one start-and-render check. A variable so tests can
// shorten it.
var probeTimeout = 20 * time.Second

// Engine is a browser binary and how to run it here.
type Engine struct {
	Bin string
	// UserAgent is what a window of this browser reports. A headless start of
	// the same binary adds "Headless" to it, which a person's browser never does.
	UserAgent string
	// NoSandbox is true when Chrome's sandbox is off, because it was turned off
	// or because this system cannot run it.
	NoSandbox bool
}

// Apply sets the sandbox flags, and for a headless start the identity and a
// desktop window size.
func (e Engine) Apply(l *launcher.Launcher, headless bool) *launcher.Launcher {
	l = Sandbox(l, e.NoSandbox)
	if headless && e.UserAgent != "" {
		l = l.Set("user-agent", e.UserAgent).Set("window-size", "1920,1080")
	}
	if server, bypass := netenv.Default().BrowserProxy(); server != "" {
		l = l.Set("proxy-server", server)
		if bypass != "" {
			l = l.Set("proxy-bypass-list", bypass)
		}
	}
	return l
}

// Sandbox turns Chrome's sandbox off or on. go-rod turns it off by itself in
// containers, so "on" has to remove that flag.
func Sandbox(l *launcher.Launcher, off bool) *launcher.Launcher {
	if off {
		return l.Set("no-sandbox").Set("disable-dev-shm-usage")
	}
	return l.Delete("no-sandbox")
}

// extraPaths are install locations launcher.LookPath does not list.
var extraPaths = []string{
	"/opt/homebrew/bin/chromium",
	"/usr/local/bin/chromium",
	"/snap/bin/chromium",
}

// Installed returns the Chrome, Chromium or Edge installed on this machine, or
// "" when there is none. A variable so tests can stand in a bare machine.
var Installed = installed

func installed() string {
	if bin, ok := launcher.LookPath(); ok {
		return bin
	}
	for _, p := range extraPaths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("chromium"); err == nil {
		return p
	}
	return ""
}

// Candidates lists the binaries to try, best first: the installed browser, then
// the downloaded copy. An explicit chromePath is the only candidate, so a
// configured browser is never replaced silently. A nil store has no copy.
func Candidates(chromePath string, store *Store) []string {
	if chromePath != "" {
		return []string{chromePath}
	}
	var out []string
	if bin := Installed(); bin != "" {
		out = append(out, bin)
	}
	if bin := store.Binary(); bin != "" {
		out = append(out, bin)
	}
	return out
}

// Select returns the first candidate that starts and renders a page. With no
// working browser and a store, it starts a download for later calls.
func Select(ctx context.Context, chromePath string, noSandbox bool, store *Store) (Engine, error) {
	err := ErrNoBrowser
	for _, bin := range Candidates(chromePath, store) {
		e, probeErr := Probe(ctx, bin, noSandbox)
		if probeErr == nil {
			return e, nil
		}
		slog.Warn("browser did not start", "bin", bin, "error", probeErr)
		err = probeErr
	}
	// After a failed download Refresh reports nothing running, so the real error
	// comes back instead of "retry" forever.
	if chromePath == "" && store.Refresh() && store.Binary() == "" {
		err = fmt.Errorf("%w (%w)", ErrDownloading, err)
	}
	return Engine{}, err
}

// probeRetry keeps a browser that fails to start from costing every caller the
// full probe time.
const probeRetry = time.Minute

type failedProbe struct {
	err error
	at  time.Time
}

var (
	probeMu sync.Mutex
	probed  = map[string]Engine{}
	failed  = map[string]failedProbe{}
)

// Probe starts bin once, renders a page and reads the browser's identity. The
// result is kept until the binary changes, for example after an auto-update.
//
// The sandbox stays on unless noSandbox is set or the process is root on Linux,
// where Chrome refuses to sandbox. On Linux only, a browser that cannot render
// with the sandbox (no user namespaces, AppArmor, some containers) is run
// without it, with a warning.
func Probe(ctx context.Context, bin string, noSandbox bool) (Engine, error) {
	// CHROME_PATH may be a command name such as "chromium".
	if !strings.ContainsRune(bin, filepath.Separator) && !strings.Contains(bin, "/") {
		found, err := exec.LookPath(bin)
		if err != nil {
			return Engine{}, fmt.Errorf("chrome: %w", err)
		}
		bin = found
	}
	info, err := os.Stat(bin)
	if err != nil {
		return Engine{}, fmt.Errorf("chrome: %w", err)
	}
	off := noSandbox || (runtime.GOOS == "linux" && os.Geteuid() == 0)
	key := fmt.Sprintf("%s|%d|%d|%t", bin, info.Size(), info.ModTime().UnixNano(), off)

	probeMu.Lock()
	defer probeMu.Unlock()
	if e, ok := probed[key]; ok {
		return e, nil
	}
	if f, ok := failed[key]; ok && time.Since(f.at) < probeRetry {
		return Engine{}, f.err
	}
	e, err := render(ctx, bin, off)
	// A slow start is often a one-off (a cold disk, a busy machine), so it gets
	// a second try.
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		e, err = render(ctx, bin, off)
	}
	// A slow start says nothing about the sandbox, so a timeout never drops it.
	if err != nil && !off && runtime.GOOS == "linux" && !errors.Is(err, context.DeadlineExceeded) {
		sandboxErr := err
		if e, err = render(ctx, bin, true); err == nil {
			slog.Warn("Chrome's sandbox cannot run on this system; pages are rendered without it. "+
				"Use a container or a host that allows unprivileged user namespaces to restore it.",
				"bin", bin, "error", sandboxErr)
		}
	}
	if err != nil {
		failed[key] = failedProbe{err, time.Now()}
		return Engine{}, err
	}
	probed[key] = e
	return e, nil
}

// render does one headless start of bin on an empty temporary profile.
func render(ctx context.Context, bin string, noSandbox bool) (engine Engine, err error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", err, ctx.Err())
		}
	}()

	dir, err := os.MkdirTemp("", "wr-probe-")
	if err != nil {
		return Engine{}, fmt.Errorf("chrome: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	l := Sandbox(launcher.New().Context(ctx).Bin(bin).UserDataDir(dir).HeadlessNew(true).Set("disable-gpu"), noSandbox)
	controlURL, err := l.Launch()
	if err != nil {
		l.Kill()
		return Engine{}, fmt.Errorf("chrome: start: %w", err)
	}
	defer func() {
		l.Kill()
		l.Cleanup()
	}()

	br := rod.New().ControlURL(controlURL).NoDefaultDevice().Context(ctx)
	if err := br.Connect(); err != nil {
		return Engine{}, fmt.Errorf("chrome: connect: %w", err)
	}
	defer func() { _ = br.Close() }()

	// A sandbox that cannot work often lets the browser start and kills it on
	// the first page, so render one.
	page, err := br.Page(proto.TargetCreateTarget{URL: "data:text/html,<p>ok</p>"})
	if err != nil {
		return Engine{}, fmt.Errorf("chrome: open a page: %w", err)
	}
	if _, err := page.Element("p"); err != nil {
		return Engine{}, fmt.Errorf("chrome: render a page: %w", err)
	}
	v, err := br.Version()
	if err != nil {
		return Engine{}, fmt.Errorf("chrome: read version: %w", err)
	}
	return Engine{Bin: bin, UserAgent: strings.ReplaceAll(v.UserAgent, "HeadlessChrome", "Chrome"), NoSandbox: noSandbox}, nil
}
