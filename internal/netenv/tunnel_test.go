package netenv

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// echo answers on a listener with whatever it is sent.
func echo(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	return ln.Addr().String()
}

func roundTrip(t *testing.T, conn net.Conn) {
	t.Helper()
	defer conn.Close()
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("got %q, %v", buf, err)
	}
}

// connectHandler tunnels to target for callers that sign in as want.
func connectHandler(t *testing.T, want, target string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") != want {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		up, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", target)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		client, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(up, buf); _ = up.Close() }()
		_, _ = io.Copy(client, up)
		_ = client.Close()
	}
}

func TestDialTunnelThroughHTTPProxies(t *testing.T) {
	target := echo(t)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bob:pw"))
	plain := httptest.NewServer(connectHandler(t, want, target))
	defer plain.Close()
	secure := httptest.NewTLSServer(connectHandler(t, want, target))
	defer secure.Close()

	for name, proxyURL := range map[string]string{
		"http":  strings.Replace(plain.URL, "://", "://bob:pw@", 1),
		"https": strings.Replace(secure.URL, "://", "://bob:pw@", 1),
	} {
		m := newMachine()
		m.set("HTTPS_PROXY", proxyURL)
		if name == "https" {
			caFile := filepath.Join(t.TempDir(), "proxy-ca.pem")
			data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: secure.Certificate().Raw})
			if err := os.WriteFile(caFile, data, 0o600); err != nil {
				t.Fatal(err)
			}
			m.set("SSL_CERT_FILE", caFile)
		}
		manager := m.manager()
		var checked string
		tr := NewTransport(TransportOptions{Manager: manager, CheckProxied: func(_ context.Context, u *url.URL) error {
			checked = u.Host
			return nil
		}})
		conn, err := tr.DialTunnel(context.Background(), "site.test:443")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		roundTrip(t, conn)
		if checked != "site.test:443" {
			t.Errorf("%s: checked %q", name, checked)
		}
	}

	m := newMachine()
	m.set("HTTPS_PROXY", plain.URL)
	_, err := NewTransport(TransportOptions{Manager: m.manager()}).DialTunnel(context.Background(), "site.test:443")
	var refused *ProxyError
	if !errors.As(err, &refused) || refused.Status != http.StatusProxyAuthRequired {
		t.Fatalf("without a sign-in: %v", err)
	}
	if strings.Contains(err.Error(), plain.Listener.Addr().String()) {
		t.Errorf("the error shows the proxy: %v", err)
	}
	blocked := errors.New("blocked")
	tr := NewTransport(TransportOptions{Manager: m.manager(), CheckProxied: func(context.Context, *url.URL) error { return blocked }})
	if _, err := tr.DialTunnel(context.Background(), "site.test:443"); !errors.Is(err, blocked) {
		t.Errorf("a refused target reached the proxy: %v", err)
	}
}

func TestDialTunnelThroughSOCKS(t *testing.T) {
	target := echo(t)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	asked := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		head := make([]byte, 2)
		if _, err := io.ReadFull(c, head); err != nil {
			return
		}
		if _, err := io.ReadFull(c, make([]byte, head[1])); err != nil {
			return
		}
		_, _ = c.Write([]byte{5, 0})
		req := make([]byte, 5)
		if _, err := io.ReadFull(c, req); err != nil || req[3] != 3 {
			return
		}
		name := make([]byte, int(req[4])+2)
		if _, err := io.ReadFull(c, name); err != nil {
			return
		}
		asked <- net.JoinHostPort(string(name[:req[4]]), strconv.Itoa(int(binary.BigEndian.Uint16(name[req[4]:]))))
		up, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", target)
		if err != nil {
			return
		}
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
		_, _ = io.Copy(c, up)
	}()
	m := newMachine()
	m.set("HTTPS_PROXY", "socks5h://"+ln.Addr().String())
	conn, err := NewTransport(TransportOptions{Manager: m.manager()}).DialTunnel(context.Background(), "site.test:443")
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, conn)
	if got := <-asked; got != "site.test:443" {
		t.Errorf("the proxy was asked for %q", got)
	}
}

func TestDialTunnelSkipsADeadProxyAndGoesDirect(t *testing.T) {
	target := echo(t)
	m := newMachine()
	m.set("HTTPS_PROXY", "http://127.0.0.1:1")
	tr := NewTransport(TransportOptions{Manager: m.manager(), Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target)
	}})
	for range 2 {
		conn, err := tr.DialTunnel(context.Background(), "site.test:443")
		if err != nil {
			t.Fatal(err)
		}
		roundTrip(t, conn)
	}
}
