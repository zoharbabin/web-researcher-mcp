package netenv

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// caFileVars are the variables enterprise tooling sets to name its CA bundle.
var caFileVars = []string{
	"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "REQUESTS_CA_BUNDLE",
	"CURL_CA_BUNDLE", "AWS_CA_BUNDLE", "GIT_SSL_CAINFO",
}

// systemRoots returns the OS certificate store even when SSL_CERT_FILE or
// SSL_CERT_DIR is set. Since Go 1.27 those replace the macOS and Windows stores,
// so a bundle that lacks the network's root breaks every connection. Go reads
// them once, on first use of the pool, so they are hidden for that one read.
// The files they name are added back by loadRoots.
func systemRoots() *x509.CertPool {
	saved := map[string]string{}
	for _, k := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			saved[k] = v
			_ = os.Unsetenv(k)
		}
	}
	defer func() {
		for k, v := range saved {
			_ = os.Setenv(k, v)
		}
	}()
	pool, err := x509.SystemCertPool()
	if err != nil {
		slog.Warn("system certificate store unavailable", "err", err)
		return nil
	}
	return pool
}

// Where Go looks for the system store on Linux.
var (
	linuxCAFiles = []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
		"/etc/ssl/cert.pem",
	}
	linuxCADirs = []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}
)

// systemCAPaths lists the files the Linux system store is made of, as they are
// now. Go reads them once per process. Reading them again picks up a
// certificate IT adds while the server runs, and drops one IT removes.
func systemCAPaths() []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	paths := append([]string{}, linuxCAFiles...)
	for _, dir := range linuxCADirs {
		paths = append(paths, filesIn(dir)...)
	}
	return paths
}

func filesIn(dir string) (paths []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	return paths
}

// loadRoots adds every named CA file to the OS store. It returns nil roots when
// there is nothing to add, and a fingerprint that moves when a file changes.
func (m *Manager) loadRoots(prev *state) (pool *x509.CertPool, info []string, print string) {
	if m.opts.BaseRoots == nil {
		return nil, nil, ""
	}
	var paths []string
	system := map[string]bool{}
	if m.opts.SystemCA != nil {
		for _, p := range m.opts.SystemCA() {
			paths = append(paths, p)
			system[p] = true
		}
	}
	for _, k := range caFileVars {
		if v := m.opts.Getenv(k); v != "" {
			paths = append(paths, v)
		}
	}
	for _, dir := range filepath.SplitList(m.opts.Getenv("SSL_CERT_DIR")) {
		paths = append(paths, filesIn(dir)...)
	}

	// The fingerprint is of the files' contents, not their size and time: a
	// bundle swapped for another with both kept must not leave the old trust.
	type bundle struct {
		path string
		data []byte
		n    int
	}
	var fp strings.Builder
	var files []bundle
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 10<<20 {
			continue
		}
		data, err := os.ReadFile(p) // #nosec G304 G703 -- paths come from the operator's own environment
		if err != nil {
			continue
		}
		fmt.Fprintf(&fp, "%s:%x;", p, sha256.Sum256(data))
		files = append(files, bundle{path: p, data: data})
	}
	// Unchanged files are not parsed again.
	if prev != nil && prev.caPrint == fp.String() {
		return prev.roots, prev.caInfo, prev.caPrint
	}
	var bundles []bundle
	fromFiles := false // the system store itself could be read again
	for _, b := range files {
		if b.n = countCertificates(b.data); b.n > 0 {
			bundles = append(bundles, b)
			fromFiles = fromFiles || system[b.path]
		}
	}
	// The store as it is now, where its files can be read. Otherwise the copy
	// Go took at startup. Once the files were the store, that copy is not used
	// again: it still holds what was removed from them since.
	if fromFiles {
		m.systemCARead.Store(true)
	}
	fromFiles = m.systemCARead.Load()
	if len(bundles) == 0 && !fromFiles {
		return nil, nil, fp.String()
	}
	if fromFiles {
		pool = x509.NewCertPool()
	} else {
		pool = m.opts.BaseRoots.Clone()
	}
	for _, b := range bundles {
		pool.AppendCertsFromPEM(b.data)
		if !system[b.path] {
			info = append(info, fmt.Sprintf("%s (%d certificates)", b.path, b.n))
		}
	}
	return pool, info, fp.String()
}

func countCertificates(data []byte) (n int) {
	for {
		var block *pem.Block
		block, data = pem.Decode(bytes.TrimSpace(data))
		if block == nil {
			return n
		}
		if block.Type == "CERTIFICATE" {
			n++
		}
	}
}
