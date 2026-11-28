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

	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
)

// TestScrapeBrowserNeverSavesDownloads checks that the browser tier never writes
// a file to disk when a URL serves an attachment, in the default context and in
// the incognito context used for cookie-bearing scrapes. Before the fix, every
// visit in the default context saved a copy to ~/Downloads.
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
