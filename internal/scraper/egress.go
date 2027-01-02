package scraper

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

// egressProxy is the proxy the browser sends all its traffic to. Chromium dials
// on its own, so this is what puts its connections under the same rules as the
// HTTP tiers: private addresses are refused at dial time with the address
// pinned, WebSockets included, and the route follows the machine's network
// settings. It listens on loopback and needs a password only this process has.
type egressProxy struct {
	addr     string
	password string
	policy   egressPolicy
	// transport has its own connection pool, so policies never share one.
	transport *netenv.Transport
}

// egressPolicy is what one proxy may reach: every private address
// (ALLOW_PRIVATE_IPS), or the listed hosts, or public sites only.
type egressPolicy struct{ allowPrivate, listedHosts bool }

const egressUser = "web-researcher"

var (
	egressMu sync.Mutex
	egresses = map[egressPolicy]*egressProxy{}
	signIns  = &signInSites{}
)

// signInSites holds the addresses (scheme://host:port) for which the machine's proxy
// asked for a sign-in only the browser itself might manage (NTLM, Kerberos),
// with the proxy that asked. A page at such an address is loaded with the
// browser talking to that proxy, and to nothing else. The list is emptied when
// the network settings change.
type signInSites struct {
	mu    sync.Mutex
	at    networkState
	proxy map[string]string // scheme://host:port -> proxy, as Chromium's proxy-server setting
}

// add records err if it is such a refusal for addr. A proxy that asks for a
// name and password is not recorded: the browser has none to give, so the page
// stays on the filtering proxy and the error says what to set.
func (s *signInSites) add(addr string, err error) {
	var refusal *netenv.ProxyError
	if !errors.As(err, &refusal) || !refusal.BrowserSignIn() {
		return
	}
	now := currentNetwork()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at != now || len(s.proxy) >= 1000 {
		s.at, s.proxy = now, map[string]string{}
	}
	if len(s.proxy) == 0 {
		slog.Warn("the network proxy needs a sign-in the server cannot do; for such sites the browser signs in by itself")
	}
	s.proxy[strings.ToLower(addr)] = refusal.Server()
}

// proxyFor returns the proxy the browser has to sign in to for a page at addr,
// or "" for a page that goes through the filtering proxy like any other.
func (s *signInSites) proxyFor(addr string) string {
	now := currentNetwork()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at != now {
		return ""
	}
	return s.proxy[strings.ToLower(addr)]
}

// signInRules is the proxy setting for a browser that signs in to the machine's
// proxy at server by itself. Pages and what they load go to that proxy.
// WebSockets go to a dead end: Chromium does not pause them for a check as it
// does other requests, so on this route a page gets none. WebRTC is taken from
// the page for the same reason (noPeerConnections).
func signInRules(server string) (string, error) {
	hole, err := deadEnd()
	if err != nil {
		return "", err
	}
	return "http=" + server + ";https=" + server + ";socks=socks5://" + hole, nil
}

var (
	deadEndMu   sync.Mutex
	deadEndAddr string
)

// deadEnd is the address of a loopback listener that closes every connection
// at once. Once started it lives as long as the process.
func deadEnd() (string, error) {
	deadEndMu.Lock()
	defer deadEndMu.Unlock()
	if deadEndAddr != "" {
		return deadEndAddr, nil
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	deadEndAddr = ln.Addr().String()
	go func() {
		for {
			conn, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			_ = conn.Close()
		}
	}()
	return deadEndAddr, nil
}

type networkState struct {
	manager    *netenv.Manager
	generation uint64
}

func currentNetwork() networkState {
	m := netenv.Default()
	return networkState{m, m.Generation()}
}

// egressFor returns the running proxy for one policy, starting it on first use.
// It lives as long as the process.
func egressFor(policy egressPolicy) (*egressProxy, error) {
	egressMu.Lock()
	defer egressMu.Unlock()
	if e := egresses[policy]; e != nil {
		return e, nil
	}
	secret := make([]byte, 24)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &egressProxy{
		addr:     ln.Addr().String(),
		password: base64.RawURLEncoding.EncodeToString(secret),
		policy:   policy,
		// The browser asked for these bytes, so they pass through unchanged.
		transport: newSSRFSafeTransport(policy.allowPrivate, &http.Transport{
			DisableCompression:  true,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 10,
			IdleConnTimeout:     90 * time.Second,
		}),
	}
	server := &http.Server{Handler: e, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		err := server.Serve(ln)
		slog.Warn("browser proxy stopped; the next scrape starts a new one", "error", err)
		egressMu.Lock()
		defer egressMu.Unlock()
		if egresses[policy] == e {
			delete(egresses, policy)
		}
	}()
	egresses[policy] = e
	return e, nil
}

// server is the value for Chromium's --proxy-server flag.
func (e *egressProxy) server() string { return "http://" + e.addr }

func (e *egressProxy) authorized(r *http.Request) bool {
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(egressUser+":"+e.password))
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), []byte(want)) == 1
}

func (e *egressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !e.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="web-researcher"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	if !e.policy.listedHosts {
		r = r.WithContext(withoutPrivateHosts(r.Context()))
	}
	if r.Method == http.MethodConnect {
		e.tunnel(w, r)
		return
	}
	e.forward(w, r)
}

// fail answers a request that could not be carried out.
func (e *egressProxy) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrSSRFBlocked) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusBadGateway)
}

// wantsSignIn reports a refusal to open a tunnel for lack of a sign-in. Only the
// machine's proxy can cause it: a website's answer comes inside a tunnel.
func wantsSignIn(err error) bool {
	var proxy *netenv.ProxyError
	return errors.As(err, &proxy) && proxy.Status == http.StatusProxyAuthRequired
}

// confirmSignIn checks a 407 that came back for a plain-HTTP request, which a
// website can send as well as a proxy.
func (e *egressProxy) confirmSignIn(r *http.Request) {
	addr := r.URL.Host
	if r.URL.Port() == "" {
		addr = net.JoinHostPort(r.URL.Hostname(), "80")
	}
	// Asked as the same plain-HTTP request, path and all, so the answer comes
	// from the proxy that request went through. A site reached directly has no
	// such proxy.
	like := &url.URL{Scheme: "http", Host: addr, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	conn, err := e.transport.DialTunnelFor(r.Context(), like)
	if err == nil {
		_ = conn.Close()
		return
	}
	signIns.add("http://"+addr, err)
}

func (e *egressProxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := e.transport.DialTunnel(r.Context(), r.Host)
	if err != nil {
		// A tunnel carries a secure page. A sign-in asked for it says nothing
		// about a plain-HTTP page on the same port.
		signIns.add("https://"+r.Host, err)
		e.fail(w, err)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer func() { _ = client.Close() }()
	_ = client.SetDeadline(time.Time{})
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(dst io.Writer, src io.Reader) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go pipe(upstream, buffered.Reader)
	go pipe(client, upstream)
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

// hopHeaders belong to one connection and are not passed on.
var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// forward carries a plain-HTTP request. Redirects go back to the browser, so
// each hop is a new request with its own check.
func (e *egressProxy) forward(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	if r.ContentLength == 0 {
		out.Body = nil
	}
	for _, h := range hopHeaders {
		out.Header.Del(h)
	}
	res, err := e.transport.RoundTrip(out)
	if err != nil {
		if wantsSignIn(err) {
			e.confirmSignIn(r)
		}
		e.fail(w, err)
		return
	}
	defer func() { _ = res.Body.Close() }()
	// Passed on, this would read as a challenge from this proxy.
	if res.StatusCode == http.StatusProxyAuthRequired {
		e.confirmSignIn(r)
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	for _, h := range hopHeaders {
		res.Header.Del(h)
	}
	for name, values := range res.Header {
		w.Header()[name] = values
	}
	// Left unset, the server would guess a type and could override the page's
	// own character set.
	if _, ok := res.Header["Content-Type"]; !ok {
		w.Header()["Content-Type"] = nil
	}
	w.WriteHeader(res.StatusCode)
	flush := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			_ = flush.Flush()
		}
		if rerr != nil {
			return
		}
	}
}

// ownsChallenge reports whether a sign-in request Chromium received is this
// proxy's. The password is given to nobody else.
func (e *egressProxy) ownsChallenge(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host == e.addr
}
