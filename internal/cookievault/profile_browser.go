package cookievault

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// ErrBrowserLaunch is returned when the browser cannot be started or reached.
var ErrBrowserLaunch = errors.New("cookievault: could not start the browser")

const (
	browserExitWait    = 10 * time.Second
	browserConnectWait = 20 * time.Second
	browserCloseWait   = 5 * time.Second
)

// lookPath finds an installed browser; a variable so tests can stub it.
var lookPath = launcher.LookPath

// ResolveBrowser returns the explicit chromePath, else the browser installed on
// the machine (Chrome first), else "" (go-rod then downloads Chromium). Login
// and profile scrape both use it, so a profile is always opened by the binary
// that created it (see issue #775).
func ResolveBrowser(chromePath string) string {
	if chromePath != "" {
		return chromePath
	}
	if bin, ok := lookPath(); ok {
		return bin
	}
	return ""
}

// BrowserLaunch describes one browser started on a tool-owned profile dir.
type BrowserLaunch struct {
	Bin      string // browser binary; "" lets go-rod pick one
	Dir      string // profile (user data) dir; never deleted here
	Headless bool
	// NoSandbox turns Chrome's sandbox off. Set it only where the OS cannot run the
	// sandbox (a container without user namespaces, CI); root always needs it.
	NoSandbox bool
}

// newLauncher builds the flags. Login and scrape share them so the profile sees
// the same browser both times. There is deliberately no user-agent, timezone,
// stealth or incognito override: LinkedIn kept a profile signed in for 13 h
// without any (issue #775, rule 7). Add one only with a failing live test.
func (o BrowserLaunch) newLauncher() *launcher.Launcher {
	l := launcher.New().
		UserDataDir(o.Dir).
		Set("no-first-run").
		Delete("enable-automation").
		// Hides navigator.webdriver, which sites read as "this is a bot" and use to
		// drop the session. A base flag, not a fingerprint override (issue #775).
		Set("disable-blink-features", "AutomationControlled").
		// go-rod turns site isolation off by default. A browser that holds a login
		// must keep Chrome's stock isolation between sites.
		Delete("disable-site-isolation-trials").
		Set("disable-features", "TranslateUI")
	if o.Bin != "" {
		l = l.Bin(o.Bin)
	}
	if o.Headless {
		l = l.HeadlessNew(true).Set("disable-gpu")
	} else {
		l = l.Headless(false)
	}
	if o.NoSandbox || os.Geteuid() == 0 {
		l = l.Set("no-sandbox").Set("disable-dev-shm-usage")
	}
	return l
}

// ProfileBrowser is a running browser on a profile dir.
type ProfileBrowser struct {
	// Browser is the connected go-rod handle.
	Browser *rod.Browser
	once    sync.Once

	// Port mode (Windows fallback only): a loopback debug port.
	l    *launcher.Launcher
	addr string

	// Pipe mode: the browser process and its DevTools pipes.
	pid        int
	exited     chan struct{}
	kill       func()
	closePipes func()
}

// LaunchBrowser starts a browser per o and connects to it. A failed start is
// retried once, after clearing stale singleton locks, because a browser that was
// killed earlier can leave them behind. Always call Shutdown.
func LaunchBrowser(o BrowserLaunch) (*ProfileBrowser, error) {
	b, err := launchOnce(o)
	if err == nil {
		return b, nil
	}
	slog.Warn("browser start failed; retrying once", "err", err)
	for name := range excludedProfileFiles {
		_ = os.Remove(filepath.Join(o.Dir, name))
	}
	time.Sleep(500 * time.Millisecond)
	return launchOnce(o)
}

func launchOnce(o BrowserLaunch) (*ProfileBrowser, error) {
	pb, err := launchPipe(o)
	if err == nil || !portFallback {
		return pb, err
	}
	// Windows only: a Chrome without the pipe switch cannot be reached this way.
	slog.Warn("devtools pipe unavailable; using a loopback debug port")
	l := o.newLauncher()
	controlURL, err := l.Launch()
	if err != nil {
		l.Kill()
		return nil, fmt.Errorf("%w: %w", ErrBrowserLaunch, err)
	}
	u, err := url.Parse(controlURL)
	if err != nil {
		l.Kill()
		return nil, fmt.Errorf("%w: %w", ErrBrowserLaunch, err)
	}
	br := rod.New().ControlURL(controlURL)
	if err := br.Connect(); err != nil {
		l.Kill()
		return nil, fmt.Errorf("%w: %w", ErrBrowserLaunch, err)
	}
	pb = &ProfileBrowser{Browser: br, l: l, addr: u.Host}
	if err := denyDownloads(br); err != nil {
		pb.Shutdown()
		return nil, fmt.Errorf("%w: %w", ErrBrowserLaunch, err)
	}
	return pb, nil
}

// denyDownloads stops the profile browser from saving files. Scrapes with a
// profile open URLs chosen by the caller, and a document or attachment URL
// would otherwise land in the host's download folder on every visit. The call
// is bounded like Connect, so a browser that stops answering cannot hold a
// lease or a browser slot.
func denyDownloads(br *rod.Browser) error {
	return proto.BrowserSetDownloadBehavior{Behavior: proto.BrowserSetDownloadBehaviorBehaviorDeny}.Call(br.Timeout(browserConnectWait))
}

// Shutdown closes the browser and waits until its process has exited, so
// Chromium has written the profile (cookies included) to disk. Killing it right
// after Close loses cookies set in the last moments: measured 2026-10-13
// (issue #775). It never deletes the profile dir. Safe to call more than once.
func (b *ProfileBrowser) Shutdown() {
	b.once.Do(func() {
		if b.Browser != nil {
			closed := make(chan struct{})
			go func() { _ = b.Browser.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(browserCloseWait):
			}
		}
		if b.exited != nil {
			b.waitPipeExit()
			return
		}
		deadline := time.Now().Add(browserExitWait)
		for time.Now().Before(deadline) {
			dialer := net.Dialer{Timeout: 200 * time.Millisecond}
			c, err := dialer.DialContext(context.Background(), "tcp", b.addr)
			if err != nil {
				return // debug port closed: the process is gone
			}
			_ = c.Close()
			time.Sleep(100 * time.Millisecond)
		}
		slog.Warn("browser did not exit in time; killing it")
		b.l.Kill()
	})
}

// waitPipeExit waits for the browser process, killing it only after the clean
// exit window has passed, then closes the pipes.
func (b *ProfileBrowser) waitPipeExit() {
	select {
	case <-b.exited:
	case <-time.After(browserExitWait):
		slog.Warn("browser did not exit in time; killing it")
		b.kill()
		select {
		case <-b.exited:
		case <-time.After(2 * time.Second):
		}
	}
	b.closePipes()
}
