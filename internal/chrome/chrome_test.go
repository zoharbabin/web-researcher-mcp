package chrome

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
)

func installedOrSkip(t *testing.T) string {
	t.Helper()
	bin := Installed()
	if bin == "" {
		t.Skip("no browser installed")
	}
	return bin
}

func TestCandidatesExplicitPathWins(t *testing.T) {
	t.Parallel()
	got := Candidates("/explicit/chromium", nil)
	if len(got) != 1 || got[0] != "/explicit/chromium" {
		t.Fatalf("Candidates = %v, want only the explicit path", got)
	}
}

// go-rod adds no-sandbox by itself in containers, so the flag has to be removed
// when the sandbox is wanted.
func TestSandboxFlag(t *testing.T) {
	t.Parallel()
	added := launcher.New().Set("no-sandbox")
	if Sandbox(added, false).Has(flags.NoSandbox) {
		t.Error("no-sandbox still set with the sandbox on")
	}
	if !Sandbox(launcher.New(), true).Has(flags.NoSandbox) {
		t.Error("no-sandbox missing with the sandbox off")
	}
}

func TestApplyIdentityOnlyHeadless(t *testing.T) {
	t.Parallel()
	e := Engine{UserAgent: "Mozilla/5.0 test"}
	if e.Apply(launcher.New(), false).Has("user-agent") {
		t.Error("a visible window must report itself unchanged")
	}
	l := e.Apply(launcher.New(), true)
	if l.Get("user-agent") != e.UserAgent || !l.Has("window-size") {
		t.Errorf("headless start: user-agent %q, window-size %v", l.Get("user-agent"), l.Has("window-size"))
	}
}

func TestProbeReportsTheRealBrowser(t *testing.T) {
	bin := installedOrSkip(t)
	e, err := Probe(context.Background(), bin, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.UserAgent, "Chrome/") || strings.Contains(e.UserAgent, "Headless") {
		t.Errorf("UserAgent = %q", e.UserAgent)
	}
	t.Logf("sandbox=%v %s", !e.NoSandbox, e.UserAgent)
	if runtime.GOOS != "linux" && e.NoSandbox {
		t.Error("the sandbox must stay on")
	}
}

func TestProbeHonorsNoSandbox(t *testing.T) {
	bin := installedOrSkip(t)
	e, err := Probe(context.Background(), bin, true)
	if err != nil {
		t.Fatal(err)
	}
	if !e.NoSandbox {
		t.Error("NoSandbox not honored")
	}
}

func TestProbeMissingBinary(t *testing.T) {
	t.Parallel()
	if _, err := Probe(context.Background(), filepath.Join(t.TempDir(), "none"), false); err == nil {
		t.Fatal("want an error")
	}
}

// A browser that only starts without its sandbox: Linux falls back to running it
// that way, every other system refuses.
func TestProbeSandboxFallback(t *testing.T) {
	bin := installedOrSkip(t)
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a shell script and a non-root user")
	}
	wrapper := filepath.Join(t.TempDir(), "chrome-needs-no-sandbox")
	script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = --no-sandbox ] && exec '" + bin + "' \"$@\"; done\nexit 1\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must run
		t.Fatal(err)
	}
	e, err := Probe(context.Background(), wrapper, false)
	if runtime.GOOS == "linux" {
		if err != nil || !e.NoSandbox {
			t.Fatalf("Linux: engine %+v, err %v, want a run without the sandbox", e, err)
		}
		return
	}
	if err == nil {
		t.Fatalf("the sandbox was dropped on %s", runtime.GOOS)
	}
}

// A first start that hangs, for example on a cold disk, gets a second try.
func TestProbeRetriesASlowStart(t *testing.T) {
	bin := installedOrSkip(t)
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	old := probeTimeout
	probeTimeout = 10 * time.Second
	t.Cleanup(func() { probeTimeout = old })

	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	wrapper := filepath.Join(dir, "chrome-slow-first-start")
	script := "#!/bin/sh\n[ -e '" + marker + "' ] || { : > '" + marker + "'; exec sleep 60; }\nexec '" + bin + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must run
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), wrapper, os.Getenv("CI") != "" && runtime.GOOS == "linux"); err != nil {
		t.Fatal(err)
	}
}

// CHROME_PATH may name a command on PATH.
func TestProbeCommandName(t *testing.T) {
	bin := installedOrSkip(t)
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nexec '" + bin + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "my-browser"), []byte(script), 0o700); err != nil { // #nosec G306 -- test script must run
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := Probe(context.Background(), "my-browser", os.Getenv("CI") != "" && runtime.GOOS == "linux"); err != nil {
		t.Fatal(err)
	}
}
