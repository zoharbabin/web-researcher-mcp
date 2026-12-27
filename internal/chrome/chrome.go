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
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// ErrNoBrowser means this machine has no browser to render pages with.
var ErrNoBrowser = errors.New("chrome: no browser found")

// probeTimeout bounds one start-and-render check.
const probeTimeout = 20 * time.Second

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
// "" when there is none.
func Installed() string {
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

// Candidates lists the binaries to try, best first. An explicit chromePath is
// the only candidate, so a configured browser is never replaced silently.
func Candidates(chromePath string) []string {
	if chromePath != "" {
		return []string{chromePath}
	}
	if bin := Installed(); bin != "" {
		return []string{bin}
	}
	return nil
}

// Select returns the first candidate that starts and renders a page.
func Select(ctx context.Context, chromePath string, noSandbox bool) (Engine, error) {
	err := ErrNoBrowser
	for _, bin := range Candidates(chromePath) {
		e, probeErr := Probe(ctx, bin, noSandbox)
		if probeErr == nil {
			return e, nil
		}
		slog.Warn("browser did not start", "bin", bin, "error", probeErr)
		err = probeErr
	}
	return Engine{}, err
}

var (
	probeMu sync.Mutex
	probed  = map[string]Engine{}
)

// Probe starts bin once, renders a page and reads the browser's identity. The
// result is kept until the binary changes, for example after an auto-update.
//
// The sandbox stays on unless noSandbox is set or the process is root on Linux,
// where Chrome refuses to sandbox. On Linux only, a browser that cannot render
// with the sandbox (no user namespaces, AppArmor, some containers) is run
// without it, with a warning.
func Probe(ctx context.Context, bin string, noSandbox bool) (Engine, error) {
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
	e, err := render(ctx, bin, off)
	if err != nil && !off && runtime.GOOS == "linux" && ctx.Err() == nil {
		sandboxErr := err
		if e, err = render(ctx, bin, true); err == nil {
			slog.Warn("Chrome's sandbox cannot run on this system; pages are rendered without it. "+
				"Use a container or a host that allows unprivileged user namespaces to restore it.",
				"bin", bin, "error", sandboxErr)
		}
	}
	if err != nil {
		return Engine{}, err
	}
	probed[key] = e
	return e, nil
}

// render does one headless start of bin on an empty temporary profile.
func render(ctx context.Context, bin string, noSandbox bool) (Engine, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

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
