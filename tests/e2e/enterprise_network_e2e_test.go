//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
)

// corporateProxy is a network that lets nothing out except through a proxy that
// wants a sign-in and re-signs HTTPS with the company's own authority. It
// answers for the sites itself, so the test needs no internet.
type corporateProxy struct {
	t     *testing.T
	mu    sync.Mutex
	ca    *x509.Certificate
	caKey *ecdsa.PrivateKey
	hosts map[string]int
}

// proxyPassword is made up for the test proxy, new on every run.
var proxyPassword = "pw" + strconv.FormatInt(time.Now().UnixNano(), 36)

// rotate starts signing with a new authority and returns it as PEM.
func (c *corporateProxy) rotate() []byte {
	c.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		c.t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "Corp Inspection CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		c.t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		c.t.Fatal(err)
	}
	c.mu.Lock()
	c.ca, c.caKey = cert, key
	c.mu.Unlock()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (c *corporateProxy) leaf(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{hello.ServerName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.ca, &key.PublicKey, c.caKey)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func (c *corporateProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:"+proxyPassword))
	if r.Header.Get("Proxy-Authorization") != want {
		w.Header().Set("Proxy-Authenticate", `Basic realm="corp"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	if r.Method != http.MethodConnect {
		c.site(w, r)
		return
	}
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		c.t.Error(err)
		return
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	inner := tls.Server(conn, &tls.Config{GetCertificate: c.leaf, MinVersion: tls.VersionTLS12})
	defer inner.Close()
	reader := bufio.NewReader(inner)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		rec := httptest.NewRecorder()
		c.site(rec, req)
		res := rec.Result()
		res.ContentLength = int64(rec.Body.Len())
		if err := res.Write(inner); err != nil {
			return
		}
	}
}

// site is every public website this network can reach.
func (c *corporateProxy) site(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	c.mu.Lock()
	c.hosts[host]++
	c.mu.Unlock()
	article := "<article>" + strings.Repeat("<p>Quarterly report text that only the company network can reach.</p>", 12) + "</article>"
	switch {
	case host == "search.example.test":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"url":"https://docs.example.test/page","title":"Report through the proxy","content":"snippet"}]}`)
	case host == "app.example.test":
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><body><div id="root"></div><script>document.getElementById("root").innerHTML =
			"<article>" + "<p>Drawn by a script in the browser tier.</p>".repeat(12) + "</article>"</script></body></html>`)
	default:
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><head><title>Report</title></head><body>"+article+"</body></html>")
	}
}

type toolReply struct {
	text    string
	isError bool
}

func (h *mcpTestHarness) tool(id int, name string, args map[string]any) toolReply {
	h.t.Helper()
	h.send(jsonRPCRequest{JSONRPC: "2.0", ID: id, Method: "tools/call", Params: map[string]any{"name": name, "arguments": args}})
	for {
		resp := h.readResponse()
		if resp.ID != float64(id) {
			continue
		}
		var result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			h.t.Fatalf("%s: %v (%s)", name, err, resp.Error)
		}
		var text strings.Builder
		for _, c := range result.Content {
			text.WriteString(c.Text)
		}
		return toolReply{text.String(), result.IsError}
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Named TestMCPLifecycle_ so that the PR workflow's E2E step, which picks
// tests by prefix, runs it.
func TestMCPLifecycle_EnterpriseNetwork(t *testing.T) {
	corp := &corporateProxy{t: t, hosts: map[string]int{}}
	caPEM := corp.rotate()
	proxy := httptest.NewServer(corp)
	defer proxy.Close()
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><article>"+strings.Repeat("<p>Internal wiki page about the deployment process.</p>", 12)+"</article></body></html>")
	}))
	defer wiki.Close()
	wikiByName := strings.Replace(wiki.URL, "127.0.0.1", "localhost", 1)

	dir := t.TempDir()
	caFile := filepath.Join(dir, "corp-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	// Only what a managed laptop would give the server; none of the test
	// runner's own proxy or certificate settings.
	cmd := exec.CommandContext(t.Context(), buildBinary(t))
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir(),
		"HTTPS_PROXY=" + strings.Replace(proxy.URL, "://", "://alice:"+proxyPassword+"@", 1),
		"HTTP_PROXY=" + strings.Replace(proxy.URL, "://", "://alice:"+proxyPassword+"@", 1),
		"SSL_CERT_FILE=" + caFile,
		"SEARCH_PROVIDER=searxng", "SEARXNG_URL=https://search.example.test",
		"ALLOW_PRIVATE_HOSTS=localhost",
		"JINA_READER_DISABLED=true", "CHROME_AUTO_DOWNLOAD=false",
		"CACHE_DIR=" + filepath.Join(dir, "cache"), "SESSION_DATA_DIR=" + filepath.Join(dir, "sessions"),
	}
	if os.Getenv("CHROME_NO_SANDBOX") != "" {
		cmd.Env = append(cmd.Env, "CHROME_NO_SANDBOX="+os.Getenv("CHROME_NO_SANDBOX"))
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	h := &mcpTestHarness{t: t, cmd: cmd, scanner: scanner, stdin: stdin}
	defer func() {
		h.shutdown()
		if t.Failed() {
			t.Log(stderr.String())
		}
		if strings.Contains(stderr.String(), proxyPassword) {
			t.Error("the proxy password is in the log")
		}
	}()
	h.send(jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "initialize", Params: map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "enterprise-e2e", "version": "1"},
	}})
	h.readResponse()
	h.send(jsonRPCRequest{JSONRPC: "2.0", Method: "notifications/initialized"})

	read := func(id int, url, want string) {
		t.Helper()
		got := h.tool(id, "scrape_page", map[string]any{"url": url})
		if got.isError || !strings.Contains(got.text, want) {
			t.Errorf("scrape %s: error=%v %.400s", url, got.isError, got.text)
		}
	}

	t.Run("search through the proxy", func(t *testing.T) {
		got := h.tool(2, "web_search", map[string]any{"query": "quarterly report"})
		if got.isError || !strings.Contains(got.text, "Report through the proxy") {
			t.Errorf("error=%v %.400s", got.isError, got.text)
		}
	})
	t.Run("read an inspected HTTPS page", func(t *testing.T) {
		read(3, "https://docs.example.test/page", "only the company network")
	})
	t.Run("render a script page in the browser", func(t *testing.T) {
		if chrome.Installed() == "" {
			t.Skip("no browser installed")
		}
		read(4, "http://app.example.test/spa", "Drawn by a script")
	})
	t.Run("read a listed internal site", func(t *testing.T) {
		read(5, wikiByName+"/wiki", "Internal wiki page")
	})
	t.Run("refuse an unlisted internal address", func(t *testing.T) {
		got := h.tool(6, "scrape_page", map[string]any{"url": wiki.URL + "/wiki"})
		if !got.isError || strings.Contains(got.text, "Internal wiki page") || !strings.Contains(got.text, "ALLOW_PRIVATE_HOSTS") {
			t.Errorf("error=%v %.400s", got.isError, got.text)
		}
	})
	t.Run("refuse cloud metadata", func(t *testing.T) {
		got := h.tool(7, "scrape_page", map[string]any{"url": "http://169.254.169.254/latest/meta-data/"})
		if !got.isError {
			t.Errorf("%.400s", got.text)
		}
		corp.mu.Lock()
		defer corp.mu.Unlock()
		if corp.hosts["169.254.169.254"] != 0 {
			t.Error("the metadata address reached the proxy")
		}
	})
	t.Run("pick up a new company certificate while running", func(t *testing.T) {
		next := corp.rotate()
		if err := os.WriteFile(caFile, append(caPEM, next...), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		// A new host, so that no open connection is reused.
		read(8, "https://handbook.example.test/page", "only the company network")
	})
}
