package chrome

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5" // #nosec G501 -- mirrors the header Google sends
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type entry struct {
	name, body string
	mode       fs.FileMode
}

func zipOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name}
		h.SetMode(e.mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(e.body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeCfT serves a version index and its archive.
type fakeCfT struct {
	version   string
	archive   []byte
	badHash   bool
	offPrefix bool
	downloads atomic.Int32
}

func (f *fakeCfT) store(t *testing.T) *Store {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.json" {
			url := srv.URL + "/dl/chrome.zip"
			if f.offPrefix {
				url = srv.URL + "/elsewhere/chrome.zip"
			}
			fmt.Fprintf(w, `{"channels":{"Stable":{"version":%q,"downloads":{"chrome":[{"platform":"linux64","url":%q}]}}}}`, f.version, url)
			return
		}
		f.downloads.Add(1)
		sum := md5.Sum(f.archive) // #nosec G401
		if f.badHash {
			sum[0]++
		}
		w.Header().Set("X-Goog-Hash", "md5="+base64.StdEncoding.EncodeToString(sum[:]))
		w.Header().Set("Content-Length", strconv.Itoa(len(f.archive)))
		_, _ = w.Write(f.archive)
	}))
	t.Cleanup(srv.Close)
	return &Store{dir: t.TempDir(), indexURL: srv.URL + "/index.json", urlPrefix: srv.URL + "/dl/", platform: "linux64", client: srv.Client()}
}

func goodArchive(t *testing.T) []byte {
	return zipOf(t,
		entry{"chrome-linux64/", "", fs.ModeDir | 0o755},
		entry{"chrome-linux64/chrome", "#!/bin/sh\n", 0o755},
		entry{"chrome-linux64/locales/en.pak", "data", 0o644},
	)
}

func TestStoreDownloadsOnceThenUpdates(t *testing.T) {
	t.Parallel()
	f := &fakeCfT{version: "1.0.0.9", archive: goodArchive(t)}
	s := f.store(t)
	ctx := context.Background()

	if s.Binary() != "" {
		t.Fatal("empty store has a binary")
	}
	for range 2 {
		if err := s.Update(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.downloads.Load(); got != 1 {
		t.Fatalf("downloads = %d, want 1 for an unchanged version", got)
	}
	first := s.Binary()
	info, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode()&0o100 == 0 {
		t.Error("the browser is not executable")
	}
	if s.InUse(first) {
		t.Error("the newest copy reported as stale")
	}

	// 1.0.0.10 is newer than 1.0.0.9; only two versions are kept.
	for _, v := range []string{"1.0.0.10", "1.0.0.11"} {
		f.version = v
		if err := s.Update(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.versions(); len(got) != 2 || got[0] != "1.0.0.11" || got[1] != "1.0.0.10" {
		t.Fatalf("versions = %v", got)
	}
	if !s.InUse(s.binaryIn(filepath.Join(s.dir, "1.0.0.10"))) {
		t.Error("an older copy in use must be reported as stale")
	}
	if s.InUse("/usr/bin/chromium") {
		t.Error("an installed browser is not the store's to replace")
	}
}

func TestStoreRejectsBadDownloads(t *testing.T) {
	t.Parallel()
	link := fs.ModeSymlink | 0o777
	cases := map[string]*fakeCfT{
		"wrong hash":         {archive: goodArchive(t), badHash: true},
		"other host or path": {archive: goodArchive(t), offPrefix: true},
		"no browser inside":  {archive: zipOf(t, entry{"readme", "x", 0o644})},
		"path outside":       {archive: zipOf(t, entry{"../escape", "x", 0o644})},
		"link outside":       {archive: zipOf(t, entry{"chrome-linux64/chrome", "x", 0o755}, entry{"chrome-linux64/out", "../../..", link})},
		"absolute link":      {archive: zipOf(t, entry{"chrome-linux64/chrome", "x", 0o755}, entry{"chrome-linux64/out", "/etc", link})},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" && strings.Contains(name, "link") {
				t.Skip("no links on Windows")
			}
			f.version = "1.0.0.1"
			s := f.store(t)
			if err := s.Update(context.Background()); err == nil {
				t.Fatal("want an error")
			}
			if s.Binary() != "" {
				t.Error("a rejected download was installed")
			}
		})
	}
}

func TestStoreKeepsLinksInside(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no links on Windows")
	}
	f := &fakeCfT{version: "1.0.0.1", archive: zipOf(t,
		entry{"chrome-linux64/real/chrome-bin", "x", 0o755},
		entry{"chrome-linux64/chrome", "real/chrome-bin", fs.ModeSymlink | 0o777},
	)}
	s := f.store(t)
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(s.Binary()); err != nil || string(got) != "x" {
		t.Fatalf("link reads %q, %v", got, err)
	}
}

func TestStoreRefresh(t *testing.T) {
	t.Parallel()
	f := &fakeCfT{version: "1.0.0.1", archive: goodArchive(t)}
	s := f.store(t)
	if !s.Refresh() {
		t.Fatal("no download started")
	}
	// The check marker is written last.
	for deadline := time.Now().Add(5 * time.Second); s.checkDue() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if s.checkDue() || s.Binary() == "" {
		t.Fatal("background download did not finish")
	}
	// A copy checked less than a day ago is left alone.
	if s.Refresh() {
		t.Fatal("download started right after a check")
	}
	old := time.Now().Add(-2 * checkEvery)
	if err := os.Chtimes(filepath.Join(s.dir, checkFile), old, old); err != nil {
		t.Fatal(err)
	}
	if !s.checkDue() {
		t.Fatal("check not due after a day")
	}
}

func TestNilStore(t *testing.T) {
	t.Parallel()
	var s *Store
	s.Refresh()
	if s.Binary() != "" || s.InUse("/x") {
		t.Fatal("a nil store must do nothing")
	}
}

func TestPlatforms(t *testing.T) {
	t.Parallel()
	for in, want := range map[[2]string]string{
		{"linux", "amd64"}: "linux64", {"linux", "arm64"}: "linux-arm64",
		{"darwin", "arm64"}: "mac-arm64", {"windows", "amd64"}: "win64",
		{"freebsd", "amd64"}: "", {"windows", "arm64"}: "",
	} {
		if got := cftPlatform(in[0], in[1]); got != want {
			t.Errorf("%v = %q, want %q", in, got, want)
		}
	}
}

func TestStoreRepairsADamagedCopy(t *testing.T) {
	t.Parallel()
	f := &fakeCfT{version: "1.0.0.1", archive: goodArchive(t)}
	s := f.store(t)
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.Binary()); err != nil {
		t.Fatal(err)
	}
	if s.Binary() != "" {
		t.Fatal("a copy with no executable still counts")
	}
	if err := s.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.Binary() == "" || f.downloads.Load() != 2 {
		t.Fatalf("binary %q after %d downloads", s.Binary(), f.downloads.Load())
	}
}

// A download that failed is not reported as still running.
func TestStoreRefreshAfterFailure(t *testing.T) {
	t.Parallel()
	f := &fakeCfT{version: "1.0.0.1", archive: goodArchive(t), badHash: true}
	s := f.store(t)
	if !s.Refresh() {
		t.Fatal("no download started")
	}
	for deadline := time.Now().Add(5 * time.Second); s.Refresh() && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if s.Refresh() {
		t.Fatal("a failed download still reports as running")
	}
}
