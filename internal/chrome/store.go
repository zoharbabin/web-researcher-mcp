package chrome

import (
	"archive/zip"
	"context"
	"crypto/md5" // #nosec G501 -- transfer check against the value Google publishes; HTTPS carries the trust
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

const (
	cftIndexURL  = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"
	cftURLPrefix = "https://storage.googleapis.com/chrome-for-testing-public/"

	checkEvery      = 24 * time.Hour
	retryAfter      = time.Hour // after a failed background download
	downloadTimeout = 15 * time.Minute
	staleWorkAfter  = time.Hour
	maxArchiveBytes = 1 << 30
	maxTreeBytes    = 3 << 30
	keepVersions    = 2

	workPrefix = "download-"
	checkFile  = "last-check"
	doneFile   = "complete"
)

// Store keeps a copy of Google's Chrome for Testing for machines with no
// browser installed. That build does not update itself, so the Store looks for
// a newer one once a day while the copy is in use.
type Store struct {
	dir       string
	indexURL  string
	urlPrefix string
	platform  string
	client    *http.Client

	mu      sync.Mutex // serializes Update
	runMu   sync.Mutex
	running bool
	tried   time.Time // last background attempt
}

// NewStore returns a Store under the user's cache directory, or nil when Google
// publishes no build that runs on this system.
func NewStore() *Store {
	platform := cftPlatform(runtime.GOOS, runtime.GOARCH)
	if platform == "" {
		return nil
	}
	// Google's Linux build needs glibc.
	if _, err := os.Stat("/etc/alpine-release"); err == nil {
		return nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil
	}
	return &Store{
		dir:       filepath.Join(cache, "web-researcher-mcp", "browser"),
		indexURL:  cftIndexURL,
		urlPrefix: cftURLPrefix,
		platform:  platform,
		client:    &http.Client{Timeout: downloadTimeout, Transport: netenv.NewTransport(netenv.TransportOptions{})},
	}
}

func cftPlatform(goos, goarch string) string {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "linux64"
	case "linux/arm64":
		return "linux-arm64"
	case "darwin/arm64":
		return "mac-arm64"
	case "darwin/amd64":
		return "mac-x64"
	case "windows/amd64":
		return "win64"
	case "windows/386":
		return "win32"
	}
	return ""
}

// binaryIn is where the browser sits inside one unpacked version.
func (s *Store) binaryIn(versionDir string) string {
	root := filepath.Join(versionDir, "chrome-"+s.platform)
	switch {
	case strings.HasPrefix(s.platform, "mac"):
		return filepath.Join(root, "Google Chrome for Testing.app", "Contents", "MacOS", "Google Chrome for Testing")
	case strings.HasPrefix(s.platform, "win"):
		return filepath.Join(root, "chrome.exe")
	}
	return filepath.Join(root, "chrome")
}

// versions lists the complete downloaded versions, newest first.
func (s *Store) versions() []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if _, ok := parseVersion(e.Name()); !ok || !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.dir, e.Name())
		// Cleaners and antivirus tools can remove the executable later.
		_, doneErr := os.Stat(filepath.Join(dir, doneFile))
		_, binErr := os.Stat(s.binaryIn(dir))
		if doneErr == nil && binErr == nil {
			out = append(out, e.Name())
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		va, _ := parseVersion(a)
		vb, _ := parseVersion(b)
		return slices.Compare(vb, va)
	})
	return out
}

func parseVersion(v string) ([]int, bool) {
	parts := strings.Split(v, ".")
	if len(parts) != 4 {
		return nil, false
	}
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// Binary returns the newest downloaded browser, or "" when there is none.
func (s *Store) Binary() string {
	if s == nil {
		return ""
	}
	if v := s.versions(); len(v) > 0 {
		return s.binaryIn(filepath.Join(s.dir, v[0]))
	}
	return ""
}

// InUse tells the Store that bin is rendering pages. For a downloaded copy it
// looks for a newer version when one is due, and reports whether one is ready.
func (s *Store) InUse(bin string) (stale bool) {
	if s == nil || !strings.HasPrefix(bin, s.dir+string(filepath.Separator)) {
		return false
	}
	s.Refresh()
	return bin != s.Binary()
}

// Refresh starts an Update in the background when there is no copy yet or the
// last check is over a day old. Only one runs at a time, and a failed one is
// not repeated for an hour. It reports whether one is running now.
func (s *Store) Refresh() (running bool) {
	if s == nil || (s.Binary() != "" && !s.checkDue()) {
		return false
	}
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.running || time.Since(s.tried) < retryAfter {
		return s.running
	}
	s.running, s.tried = true, time.Now()
	go func() {
		defer func() {
			s.runMu.Lock()
			s.running = false
			s.runMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
		defer cancel()
		if err := s.Update(ctx); err != nil {
			slog.Warn("browser download failed", "error", err)
		}
	}()
	return true
}

func (s *Store) checkDue() bool {
	info, err := os.Stat(filepath.Join(s.dir, checkFile))
	return err != nil || time.Since(info.ModTime()) > checkEvery
}

// Update downloads the current stable version unless it is already here.
func (s *Store) Update(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	s.removeStaleWork()
	version, url, err := s.latest(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(s.versions(), version) {
		slog.Info("downloading Chrome for Testing", "version", version, "into", s.dir)
		if err := s.install(ctx, version, url); err != nil {
			return err
		}
		slog.Info("Chrome for Testing is ready", "version", version)
	}
	s.prune()
	return os.WriteFile(filepath.Join(s.dir, checkFile), []byte(version+"\n"), 0o600)
}

// latest reads Google's index for the current stable version on this platform.
func (s *Store) latest(ctx context.Context) (version, url string, err error) {
	body, _, err := s.get(ctx, s.indexURL)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = body.Close() }()
	var index struct {
		Channels map[string]struct {
			Version   string `json:"version"`
			Downloads map[string][]struct {
				Platform string `json:"platform"`
				URL      string `json:"url"`
			} `json:"downloads"`
		} `json:"channels"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&index); err != nil {
		return "", "", fmt.Errorf("chrome: read the version index: %w", err)
	}
	stable := index.Channels["Stable"]
	if _, ok := parseVersion(stable.Version); !ok {
		return "", "", errors.New("chrome: the version index has no stable version")
	}
	for _, d := range stable.Downloads["chrome"] {
		if d.Platform == s.platform && strings.HasPrefix(d.URL, s.urlPrefix) {
			return stable.Version, d.URL, nil
		}
	}
	return "", "", fmt.Errorf("chrome: no download for %s", s.platform)
}

func (s *Store) get(ctx context.Context, url string) (io.ReadCloser, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("chrome: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("chrome: download: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("chrome: download: HTTP %d", resp.StatusCode)
	}
	return resp.Body, resp.Header, nil
}

// install downloads and unpacks one version in a work folder, then moves it
// into place, so a half-finished copy is never used.
func (s *Store) install(ctx context.Context, version, url string) error {
	work, err := os.MkdirTemp(s.dir, workPrefix)
	if err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()

	archive := filepath.Join(work, "chrome.zip")
	if err := s.fetch(ctx, url, archive); err != nil {
		return err
	}
	tree := filepath.Join(work, "tree")
	if err := unzip(archive, tree); err != nil {
		return err
	}
	bin := s.binaryIn(tree)
	if _, err := os.Stat(bin); err != nil {
		return fmt.Errorf("chrome: the download has no browser: %w", err)
	}
	if strings.HasPrefix(s.platform, "win") {
		allowSandbox(ctx, filepath.Dir(bin))
	}
	if err := os.WriteFile(filepath.Join(tree, doneFile), nil, 0o600); err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	target := filepath.Join(s.dir, version)
	if !slices.Contains(s.versions(), version) {
		_ = os.RemoveAll(target) // a damaged earlier copy
	}
	if err := os.Rename(tree, target); err != nil {
		// Another process finished the same version first.
		if slices.Contains(s.versions(), version) {
			return nil
		}
		return fmt.Errorf("chrome: %w", err)
	}
	return nil
}

// sandboxConfigured is how setup.exe reports success here (Chromium's
// CONFIGURE_APP_CONTAINER_SANDBOX_SUCCESS).
const sandboxConfigured = 78

// allowSandbox grants Windows app containers read access to the unpacked files,
// which Chrome's sandbox needs and an installer would have set.
func allowSandbox(ctx context.Context, dir string) {
	setup := filepath.Join(dir, "setup.exe")
	cmd := exec.CommandContext(ctx, setup, "--configure-browser-in-directory="+dir) // #nosec G204 -- path inside our own download
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err == nil || errors.As(err, &exit) && exit.ExitCode() == sandboxConfigured {
		return
	}
	slog.Warn("could not prepare the downloaded browser for its sandbox", "error", err, "output", string(out))
}

// fetch saves url to file and checks its size and, when Google sends one, hash.
func (s *Store) fetch(ctx context.Context, url, file string) error {
	body, header, err := s.get(ctx, url)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600) // #nosec G304 -- inside our work folder
	if err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	defer func() { _ = f.Close() }()
	sum := md5.New() // #nosec G401 -- see the import
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(body, maxArchiveBytes))
	if err != nil {
		return fmt.Errorf("chrome: download: %w", err)
	}
	if want, err := strconv.ParseInt(header.Get("Content-Length"), 10, 64); err == nil && want != n {
		return fmt.Errorf("chrome: download is %d bytes, want %d", n, want)
	}
	got := base64.StdEncoding.EncodeToString(sum.Sum(nil))
	for _, v := range header.Values("X-Goog-Hash") {
		for _, part := range strings.Split(v, ",") {
			if want, ok := strings.CutPrefix(strings.TrimSpace(part), "md5="); ok && want != got {
				return errors.New("chrome: download does not match its published hash")
			}
		}
	}
	return f.Close()
}

// unzip unpacks archive into dir. os.Root keeps every write inside dir, and
// links are created last so that no file is ever written through one.
func unzip(archive, dir string) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("chrome: open the download: %w", err)
	}
	defer func() { _ = z.Close() }()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("chrome: %w", err)
	}
	defer func() { _ = root.Close() }()

	var total int64
	var links []*zip.File
	for _, f := range z.File {
		name := filepath.FromSlash(strings.TrimSuffix(f.Name, "/"))
		if !filepath.IsLocal(name) {
			return fmt.Errorf("chrome: unsafe path in the download: %q", f.Name)
		}
		mode := f.Mode()
		switch {
		case mode&fs.ModeSymlink != 0:
			links = append(links, f)
		case mode.IsDir():
			err = root.MkdirAll(name, 0o700)
		default:
			var n int64
			n, err = writeFile(root, name, f, maxTreeBytes-total)
			total += n
		}
		if err != nil {
			return fmt.Errorf("chrome: unpack %q: %w", f.Name, err)
		}
	}
	for _, f := range links {
		if err := writeLink(root, f); err != nil {
			return fmt.Errorf("chrome: unpack %q: %w", f.Name, err)
		}
	}
	return nil
}

func writeFile(root *os.Root, name string, f *zip.File, limit int64) (int64, error) {
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return 0, err
	}
	in, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600|f.Mode().Perm()&0o100)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(in, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = errors.New("the download unpacks to too much data")
	}
	return n, err
}

func writeLink(root *os.Root, f *zip.File) error {
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	data, err := io.ReadAll(io.LimitReader(in, 4096))
	if err != nil {
		return err
	}
	name := filepath.FromSlash(f.Name)
	target := string(data)
	if path.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), filepath.FromSlash(target))) {
		return fmt.Errorf("unsafe link to %q", target)
	}
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	return root.Symlink(filepath.FromSlash(target), name)
}

// prune removes all but the newest versions. One older copy stays for a server
// that is still running it.
func (s *Store) prune() {
	v := s.versions()
	for _, old := range v[min(len(v), keepVersions):] {
		if err := os.RemoveAll(filepath.Join(s.dir, old)); err != nil {
			slog.Warn("could not remove an old browser", "version", old, "error", err)
		}
	}
}

// removeStaleWork clears folders left by a download that never finished.
func (s *Store) removeStaleWork() {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && strings.HasPrefix(e.Name(), workPrefix) && time.Since(info.ModTime()) > staleWorkAfter {
			_ = os.RemoveAll(filepath.Join(s.dir, e.Name()))
		}
	}
}
