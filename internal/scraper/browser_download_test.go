package scraper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
)

// TestScrapeBrowserNeverSavesDownloads checks that the browser tier never writes
// a file to disk when a URL serves an attachment, in the default context and in
// the incognito context used for cookie-bearing scrapes. Before the fix, every
// visit in the default context saved a copy to ~/Downloads. Current Chromium
// already denies downloads in a new incognito context, so that subtest guards
// against a browser default change. TestDenyDownloadsTargetsContext covers the
// explicit incognito call.
func TestScrapeBrowserNeverSavesDownloads(t *testing.T) {
	skipIfNoChrome(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home dir: %v", err)
	}
	downloads := filepath.Join(home, "Downloads")

	for _, tc := range []struct {
		name    string
		cookies bool
	}{
		{"default context", false},
		{"incognito context", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetPool(t)

			buf := make([]byte, 8)
			_, _ = rand.Read(buf)
			name := "wrm-download-probe-" + hex.EncodeToString(buf) + ".docx"
			saved := filepath.Join(downloads, name)
			t.Cleanup(func() { _ = os.Remove(saved); _ = os.Remove(saved + ".crdownload") })

			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
				w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
				_, _ = w.Write([]byte("PK\x03\x04 probe"))
			}))
			defer ts.Close()

			ctx := context.Background()
			if tc.cookies {
				u, _ := url.Parse(ts.URL)
				ctx = WithCookies(ctx, []cookievault.Cookie{hostOnly("sid", "probe", u.Hostname())})
			}
			p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
			_, _ = p.scrapeBrowser(ctx, ts.URL+"/"+name, 10000, false)

			// Chromium writes the file asynchronously after the navigation ends.
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(saved); err == nil {
					t.Fatalf("browser tier saved a download to %s", saved)
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

// TestDenyDownloadsTargetsContext checks that denyDownloads with a context ID
// overrides that context's own setting: the context is first set to save files
// into a temp dir, then denied, and a visit to an attachment must leave the dir
// empty.
func TestDenyDownloadsTargetsContext(t *testing.T) {
	skipIfNoChrome(t)
	l := launcher.New().HeadlessNew(true).Set("no-sandbox")
	u, err := l.Launch()
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	// After a failed launch Cleanup would wait for a browser that never ran.
	defer l.Cleanup()
	b := rod.New().ControlURL(u)
	if err := b.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = b.Close() }()
	inc, err := b.Incognito()
	if err != nil {
		t.Fatalf("incognito: %v", err)
	}
	dir := t.TempDir()
	if err := (proto.BrowserSetDownloadBehavior{
		Behavior:         proto.BrowserSetDownloadBehaviorBehaviorAllow,
		BrowserContextID: inc.BrowserContextID,
		DownloadPath:     dir,
	}).Call(inc); err != nil {
		t.Fatalf("allow: %v", err)
	}
	if err := denyDownloads(inc, inc.BrowserContextID); err != nil {
		t.Fatalf("denyDownloads: %v", err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="probe.docx"`)
		_, _ = w.Write([]byte("PK\x03\x04 probe"))
	}))
	defer ts.Close()
	page, err := inc.Timeout(15 * time.Second).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatalf("page: %v", err)
	}
	_ = page.Timeout(10 * time.Second).Navigate(ts.URL + "/probe.docx")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if entries, _ := os.ReadDir(dir); len(entries) > 0 {
			t.Fatalf("context saved a download after denyDownloads: %s", entries[0].Name())
		}
		time.Sleep(100 * time.Millisecond)
	}
}
