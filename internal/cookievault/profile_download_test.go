package cookievault

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
)

// TestProfileBrowserNeverSavesDownloads checks that a profile browser, which
// scrapes URLs chosen by the caller, writes no file when a URL serves an
// attachment. Before the fix, each visit saved a copy to ~/Downloads.
func TestProfileBrowserNeverSavesDownloads(t *testing.T) {
	bin, ok := launcher.LookPath()
	if !ok {
		t.Skip("no chromium/chrome binary found on this host")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home dir: %v", err)
	}
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	name := "wrm-download-probe-" + hex.EncodeToString(buf) + ".docx"
	saved := filepath.Join(home, "Downloads", name)
	t.Cleanup(func() { _ = os.Remove(saved); _ = os.Remove(saved + ".crdownload") })

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		_, _ = w.Write([]byte("PK\x03\x04 probe"))
	}))
	defer ts.Close()

	pb, err := LaunchBrowser(BrowserLaunch{Bin: bin, Dir: t.TempDir(), Headless: true, NoSandbox: os.Getenv("CI") != ""})
	if err != nil {
		t.Fatalf("LaunchBrowser: %v", err)
	}
	defer pb.Shutdown()

	page, err := pb.Browser.Timeout(15 * time.Second).Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatalf("new page: %v", err)
	}
	_ = page.Timeout(10 * time.Second).Navigate(ts.URL + "/" + name)

	// Chromium writes the file asynchronously after the navigation ends.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(saved); err == nil {
			t.Fatalf("profile browser saved a download to %s", saved)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
