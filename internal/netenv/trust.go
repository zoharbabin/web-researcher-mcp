package netenv

import (
	"bytes"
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

// systemCAPaths are the Linux bundle files. Go reads them once; reading them
// again here picks up a certificate IT adds while the server runs.
var systemCAPaths = func() []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	return []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
		"/etc/ssl/cert.pem",
	}
}()

// loadRoots adds every named CA file to the OS store. It returns nil roots when
// there is nothing to add, and a fingerprint that moves when a file changes.
func (m *Manager) loadRoots(prev *state) (pool *x509.CertPool, info []string, print string) {
	if m.opts.BaseRoots == nil {
		return nil, nil, ""
	}
	paths := append([]string{}, m.opts.CAPaths...)
	for _, k := range caFileVars {
		if v := m.opts.Getenv(k); v != "" {
			paths = append(paths, v)
		}
	}
	for _, dir := range filepath.SplitList(m.opts.Getenv("SSL_CERT_DIR")) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				paths = append(paths, filepath.Join(dir, e.Name()))
			}
		}
	}

	var fp strings.Builder
	var files []string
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
		fmt.Fprintf(&fp, "%s:%d:%d;", p, st.Size(), st.ModTime().UnixNano())
		files = append(files, p)
	}
	// Unchanged files are not parsed again.
	if prev != nil && prev.caPrint == fp.String() {
		return prev.roots, prev.caInfo, prev.caPrint
	}
	for _, p := range files {
		data, err := os.ReadFile(p) // #nosec G304 G703 -- paths come from the operator's own environment
		if err != nil {
			continue
		}
		n := countCertificates(data)
		if n == 0 {
			continue
		}
		if pool == nil {
			pool = m.opts.BaseRoots.Clone()
		}
		pool.AppendCertsFromPEM(data)
		info = append(info, fmt.Sprintf("%s (%d certificates)", p, n))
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
