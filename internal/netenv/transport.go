package netenv

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// TransportOptions shapes the connections of one Transport.
type TransportOptions struct {
	// Base is cloned for its timeouts and pool limits. Its Proxy and
	// DialContext are replaced, and RootCAs is set on its TLS config.
	Base *http.Transport
	// Dial opens direct connections. nil uses a plain dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Check runs before every request, on any route. A connection kept open
	// from an earlier request skips Dial, so a rule that depends on the request
	// belongs here.
	Check func(ctx context.Context, target *url.URL) error
	// CheckProxied runs before a request is handed to a proxy, which resolves
	// and dials the target itself, out of Dial's reach. nil allows everything.
	CheckProxied func(ctx context.Context, target *url.URL) error
	// Manager is used instead of Default when set.
	Manager *Manager
}

// Transport is an http.RoundTripper that follows the current network settings.
type Transport struct {
	opts TransportOptions

	mu    sync.Mutex
	gen   uint64
	from  *state
	cache map[string]*http.Transport // proxy URL ("" for direct) -> transport
}

// NewTransport returns a Transport.
func NewTransport(opts TransportOptions) *Transport {
	return &Transport{opts: opts, cache: map[string]*http.Transport{}}
}

func (t *Transport) manager() *Manager {
	if t.opts.Manager != nil {
		return t.opts.Manager
	}
	return Default()
}

// RoundTrip sends req the way the current settings say. Only a request that
// never left the machine is sent again: after trying the next proxy in line, or
// once after a failure that a settings change explains.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.opts.Check != nil {
		if err := t.opts.Check(req.Context(), req.URL); err != nil {
			closeBody(req) // a RoundTripper closes the body, sent or not
			return nil, err
		}
	}
	m := t.manager()
	s := m.current(req.Context(), checkEvery)
	resp, err := t.send(req, s)
	if err == nil || !neverSent(err) {
		return resp, err
	}
	next := m.current(req.Context(), forceEvery)
	if next.gen == s.gen {
		return nil, err
	}
	again, ok := rewind(req)
	if !ok {
		return nil, err
	}
	return t.send(again, next)
}

func (t *Transport) send(req *http.Request, s *state) (*http.Response, error) {
	now := t.manager().opts.Now()
	var proxyErr error
	var skipped []*url.URL
	used := false       // the body has been handed to a transport
	directDown := false // a direct attempt could not connect
	routes := s.proxiesFor(req.URL)
	for i := 0; ; i++ {
		if i == len(routes) {
			// Every route failed. Where going direct does not work, a proxy
			// skipped above may be back by now: it gets one more try.
			if !directDown || len(skipped) == 0 || s.directOK.Load() {
				break
			}
			for _, p := range skipped {
				s.dead.Delete(p.String())
			}
			routes, skipped = append(routes, skipped...), nil
		}
		proxy := routes[i]
		if proxy != nil {
			// Skip a proxy that just refused connections.
			if until, ok := s.dead.Load(proxy.String()); ok && now.Before(until.(time.Time)) {
				skipped = append(skipped, proxy)
				continue
			}
			if t.opts.CheckProxied != nil {
				if err := t.opts.CheckProxied(req.Context(), req.URL); err != nil {
					if !used {
						closeBody(req) // no transport took it
					}
					return nil, err
				}
			}
		}
		attempt := req
		if used {
			again, ok := rewind(req)
			if !ok {
				break
			}
			attempt = again
		}
		used = true
		resp, err := t.transportFor(s, proxy).RoundTrip(attempt)
		if err != nil && proxy != nil {
			err = &proxiedError{err: err, proxy: proxy}
		}
		// Move on only when the proxy itself could not be reached. A proxy that
		// answered and said no has made a decision. The error returned is always
		// the last attempt's: it says whether the request may have been sent.
		if err == nil || req.Context().Err() != nil {
			if err == nil && proxy == nil && len(routes) > 1 {
				s.directOK.Store(true)
			}
			return resp, err
		}
		if proxy == nil {
			// A PAC script may name a proxy after DIRECT: it is next when no
			// direct connection could be made.
			if i+1 < len(routes) && noConnection(err) {
				proxyErr, directDown = err, true
				continue
			}
			// Where the firewall requires the proxy, going direct fails. A proxy
			// skipped above may be back by now, so it gets one more try.
			if len(skipped) == 0 || !neverSent(err) || s.directOK.Load() {
				return resp, err
			}
			for _, p := range skipped {
				s.dead.Delete(p.String())
			}
			routes, skipped, proxyErr = append(routes, skipped...), nil, err
			continue
		}
		if !unreachable(err) {
			return resp, err
		}
		slog.Warn("proxy unreachable, trying the next route", "proxy", proxy.Host)
		s.dead.Store(proxy.String(), now.Add(deadProxyFor))
		proxyErr = err
	}
	if proxyErr == nil {
		proxyErr = errors.New("netenv: no route to send the request")
	}
	return nil, proxyErr
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

func (t *Transport) transportFor(s *state, proxy *url.URL) *http.Transport {
	key := ""
	if proxy != nil {
		key = proxy.String()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.from != s {
		if s.gen < t.gen && t.from != nil {
			return t.build(s, proxy) // a late request on old settings
		}
		t.closeLocked()
		t.from, t.gen = s, s.gen
	}
	if tr := t.cache[key]; tr != nil {
		return tr
	}
	tr := t.build(s, proxy)
	t.cache[key] = tr
	return tr
}

func (t *Transport) build(s *state, proxy *url.URL) *http.Transport {
	var tr *http.Transport
	if t.opts.Base != nil {
		tr = t.opts.Base.Clone()
	} else {
		tr = &http.Transport{
			MaxIdleConns:        100,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   true,
		}
	}
	// A custom dialer turns HTTP/2 off unless asked for, while a cloned Base
	// may already offer it in the TLS handshake.
	tr.ForceAttemptHTTP2 = true
	// One HTTP/2 connection carries every request to a host. A silent one is
	// pinged and dropped, or a connection that a firewall cut without a word
	// (after sleep, or a network switch) would fail every later request.
	h2 := http.HTTP2Config{}
	if tr.HTTP2 != nil {
		h2 = *tr.HTTP2
	}
	if h2.SendPingTimeout == 0 {
		h2.SendPingTimeout = h2PingAfter
	}
	if h2.PingTimeout == 0 {
		h2.PingTimeout = h2PingWait
	}
	tr.HTTP2 = &h2
	plain := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr.Proxy = nil
	tr.DialContext = t.opts.Dial
	if tr.DialContext == nil {
		tr.DialContext = plain.DialContext
	}
	if proxy != nil {
		// This transport dials the proxy and nothing else, so the direct
		// dialer's address rules do not apply to it.
		tr.Proxy = http.ProxyURL(proxy)
		tr.DialContext = plain.DialContext
		tr.OnProxyConnectResponse = func(_ context.Context, p *url.URL, _ *http.Request, res *http.Response) error {
			if res.StatusCode != http.StatusOK {
				return &ProxyError{Proxy: p.Host, Scheme: p.Scheme, Status: res.StatusCode, Offers: signInOffers(res.Header)}
			}
			return nil
		}
	}
	if s.roots != nil {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		tr.TLSClientConfig.RootCAs = s.roots
	}
	return tr
}

// CloseIdleConnections closes every pooled connection.
func (t *Transport) CloseIdleConnections() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeLocked()
	t.from = nil
}

func (t *Transport) closeLocked() {
	for _, tr := range t.cache {
		tr.CloseIdleConnections()
	}
	clear(t.cache)
}

// proxiedError keeps the proxy's address out of the text of a failure on the
// way through it: errors reach callers who do not own the machine.
type proxiedError struct {
	err   error
	proxy *url.URL
}

func (e *proxiedError) Error() string {
	msg := e.err.Error()
	// The addresses the connection really used: the proxy's resolved one and
	// this machine's own.
	for err := e.err; err != nil; err = errors.Unwrap(err) {
		var op *net.OpError
		if !errors.As(err, &op) {
			break
		}
		if op.Source != nil {
			msg = strings.ReplaceAll(msg, op.Source.String(), "<local>")
		}
		if op.Addr != nil {
			msg = strings.ReplaceAll(msg, op.Addr.String(), "<proxy>")
		}
		err = op
	}
	for _, addr := range []string{e.proxy.Host, e.proxy.Hostname()} {
		if len(addr) > 3 {
			msg = strings.ReplaceAll(msg, addr, "<proxy>")
		}
	}
	return msg
}

func (e *proxiedError) Unwrap() error { return e.err }

// rewind returns a copy of req whose body can be read from the start again.
func rewind(req *http.Request) (*http.Request, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return req, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	again := req.Clone(req.Context())
	again.Body = body
	return again, true
}

// How long an HTTP/2 connection may stay silent before it is pinged, and how
// long the answer may take. Variables so that tests need not wait.
var (
	h2PingAfter = 10 * time.Second
	h2PingWait  = 5 * time.Second
)

// unreachable reports a failure to open a connection to the proxy.
func unreachable(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "proxyconnect" {
		return false
	}
	var inner *net.OpError
	return errors.As(op.Err, &inner) && inner.Op == "dial"
}

// noConnection reports a direct connection that was never made: the address
// did not answer or the name did not resolve. A refusal by the caller's own
// dialer is not one, and neither is anything after the connection opened.
func noConnection(err error) bool {
	var op *net.OpError
	var dns *net.DNSError
	return (errors.As(err, &op) && op.Op == "dial") || errors.As(err, &dns)
}

// neverSent reports a failure before any of the request reached the server.
func neverSent(err error) bool {
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	var proxy *ProxyError
	// A name that did not resolve counts too: on some networks only the proxy
	// can resolve public names.
	var dns *net.DNSError
	return (errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")) ||
		errors.As(err, &cert) || errors.As(err, &proxy) || errors.As(err, &dns)
}

// ProxyError is a proxy's refusal to open a tunnel. Its text leaves the proxy's
// address out, since errors reach callers who do not own the machine.
type ProxyError struct {
	Proxy  string // host:port
	Scheme string
	Status int
	// Offers lists the sign-in methods a 407 named, in lower case.
	Offers []string
}

// BrowserSignIn reports a sign-in that this server cannot do and a browser
// can: NTLM or Kerberos. A proxy that asks for a name and password only is not
// one: the browser has none to give.
func (e *ProxyError) BrowserSignIn() bool {
	return e.Status == http.StatusProxyAuthRequired &&
		(slices.Contains(e.Offers, "ntlm") || slices.Contains(e.Offers, "negotiate"))
}

// signInOffers reads the methods from a proxy's 407. One header field can
// name several, separated by commas, and so are the settings of each: a part
// that starts with name=value is a setting, any other starts a method.
func signInOffers(h http.Header) (out []string) {
	for _, field := range h.Values("Proxy-Authenticate") {
		quoted, start := false, 0
		for i := 0; i <= len(field); i++ {
			switch {
			case i < len(field) && field[i] == '\\' && quoted:
				i++ // an escaped character inside a quoted setting
				continue
			case i < len(field) && field[i] == '"':
				quoted = !quoted
				continue
			case i < len(field) && (field[i] != ',' || quoted):
				continue
			}
			first, _, _ := strings.Cut(strings.TrimSpace(field[start:i]), " ")
			if first != "" && !strings.Contains(first, "=") {
				out = append(out, strings.ToLower(first))
			}
			start = i + 1
		}
	}
	return out
}

// Server is the proxy in the form of Chromium's proxy-server setting.
func (e *ProxyError) Server() string {
	scheme := e.Scheme
	if scheme == "" {
		scheme = "http"
	}
	return scheme + "://" + e.Proxy
}

func (e *ProxyError) Error() string {
	return fmt.Sprintf("the network proxy refused the connection: HTTP %d %s", e.Status, http.StatusText(e.Status))
}

// Explain returns what the user should do about an error caused by the
// network's settings rather than by the site, or "" for any other error. It
// also reads error text, for failures that reach it only as a string.
func Explain(err error) string {
	if err == nil {
		return ""
	}
	const untrusted = "The certificate is signed by an authority this machine does not trust. If your network inspects HTTPS, add its root certificate to the operating system's certificate store. No restart or server setting is needed."
	const signIn = "The network proxy requires a sign-in. Set HTTPS_PROXY to http://user:password@host:port. NTLM and Kerberos sign-in are not supported."
	const refused = "The network proxy blocked this address. Ask your network administrator to allow it."
	var proxy *ProxyError
	if errors.As(err, &proxy) {
		if proxy.Status == http.StatusProxyAuthRequired {
			return signIn
		}
		if proxy.Status == http.StatusForbidden {
			return refused
		}
		return ""
	}
	var unknown x509.UnknownAuthorityError
	if errors.As(err, &unknown) {
		return untrusted
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "signed by unknown authority"),
		strings.Contains(msg, "certificate is not trusted"),
		strings.Contains(msg, "err_cert_authority_invalid"):
		return untrusted
	// Not a bare "HTTP 407": a website can answer that too.
	case strings.Contains(msg, "proxy refused the connection: http 407"),
		strings.Contains(msg, "err_proxy_auth"):
		return signIn
	case strings.Contains(msg, "proxy refused the connection: http 403"):
		return refused
	}
	return ""
}
