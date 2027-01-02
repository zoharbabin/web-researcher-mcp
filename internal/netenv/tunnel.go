package netenv

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/proxy"
)

// DialTunnel opens a byte stream to addr ("host:port") along the route a
// request to it would take: direct through Dial, or through the proxy after
// CheckProxied. It is for callers that speak their own protocol over the
// connection, such as a proxy serving a browser.
func (t *Transport) DialTunnel(ctx context.Context, addr string) (net.Conn, error) {
	// A tunnel request names a host and port and no scheme. It is routed as
	// https on every port: that is what a browser tunnels, WebSockets included.
	return t.DialTunnelFor(ctx, &url.URL{Scheme: "https", Host: addr})
}

// DialTunnelFor is DialTunnel to target's host and port, with the route picked
// as for a request to target itself: its scheme whatever the port, and for
// plain HTTP its path, which a PAC script may route by.
func (t *Transport) DialTunnelFor(ctx context.Context, target *url.URL) (net.Conn, error) {
	if _, _, err := net.SplitHostPort(target.Host); err != nil {
		return nil, err
	}
	m := t.manager()
	s := m.current(ctx, checkEvery)
	conn, err := t.tunnel(ctx, s, target)
	if err == nil || !neverSent(err) {
		return conn, err
	}
	next := m.current(ctx, forceEvery)
	if next.gen == s.gen {
		return nil, err
	}
	return t.tunnel(ctx, next, target)
}

func (t *Transport) tunnel(ctx context.Context, s *state, target *url.URL) (net.Conn, error) {
	addr := target.Host
	now := t.manager().opts.Now()
	var proxyErr error
	var skipped []*url.URL
	directDown := false // a direct attempt could not connect
	routes := s.proxiesFor(target)
	for i := 0; ; i++ {
		if i == len(routes) {
			// As in send: a proxy skipped above gets one more try.
			if !directDown || len(skipped) == 0 || s.directOK.Load() || ctx.Err() != nil {
				break
			}
			for _, p := range skipped {
				s.dead.Delete(p.String())
			}
			routes, skipped = append(routes, skipped...), nil
		}
		via := routes[i]
		if via == nil {
			dial := t.opts.Dial
			if dial == nil {
				dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
			}
			conn, err := dial(ctx, "tcp", addr)
			if err == nil && len(routes) > 1 {
				s.directOK.Store(true)
			}
			// As in send: the script's next route after a failed DIRECT.
			if err != nil && i+1 < len(routes) && noConnection(err) && ctx.Err() == nil {
				proxyErr, directDown = err, true
				continue
			}
			// As in send: a proxy skipped above gets one more try.
			if err == nil || len(skipped) == 0 || !neverSent(err) || s.directOK.Load() || ctx.Err() != nil {
				return conn, err
			}
			for _, p := range skipped {
				s.dead.Delete(p.String())
			}
			routes, skipped, proxyErr = append(routes, skipped...), nil, err
			continue
		}
		if until, ok := s.dead.Load(via.String()); ok && now.Before(until.(time.Time)) {
			skipped = append(skipped, via)
			continue
		}
		if t.opts.CheckProxied != nil {
			if err := t.opts.CheckProxied(ctx, target); err != nil {
				return nil, err
			}
		}
		conn, err := dialThrough(ctx, s, via, addr)
		if err == nil {
			return conn, nil
		}
		err = &proxiedError{err: err, proxy: via}
		if !unreachable(err) || ctx.Err() != nil {
			return nil, err
		}
		slog.Warn("proxy unreachable, trying the next route", "proxy", via.Host)
		s.dead.Store(via.String(), now.Add(deadProxyFor))
		proxyErr = err
	}
	if proxyErr == nil {
		proxyErr = errors.New("netenv: no route to open the connection")
	}
	return nil, proxyErr
}

// dialThrough asks the proxy at via for a tunnel to addr. A failure to reach
// the proxy itself has the shape unreachable looks for.
func dialThrough(ctx context.Context, s *state, via *url.URL, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	server := via.Host
	if via.Port() == "" {
		server = net.JoinHostPort(via.Hostname(), map[string]string{"http": "80", "https": "443"}[via.Scheme])
	}

	if via.Scheme == "socks5" || via.Scheme == "socks5h" {
		if via.Port() == "" {
			server = net.JoinHostPort(via.Hostname(), "1080")
		}
		var auth *proxy.Auth
		if via.User != nil {
			password, _ := via.User.Password()
			auth = &proxy.Auth{User: via.User.Username(), Password: password}
		}
		// Reached first, so that a dead proxy reads like any other one.
		conn, err := dialer.DialContext(ctx, "tcp", server)
		if err != nil {
			return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
		}
		socks, err := proxy.SOCKS5("tcp", server, auth, openConn{conn})
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return socks.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
	}

	conn, err := dialer.DialContext(ctx, "tcp", server)
	if err != nil {
		return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
	}
	if via.Scheme == "https" {
		conn = tls.Client(conn, &tls.Config{ServerName: via.Hostname(), RootCAs: s.roots, MinVersion: tls.VersionTLS12})
	}
	// Closing the connection is what ends a handshake the caller gave up on.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if via.User != nil {
		password, _ := via.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(via.User.Username()+":"+password)))
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = conn.Close()
		return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, &ProxyError{Proxy: via.Host, Scheme: via.Scheme, Status: res.StatusCode, Offers: signInOffers(res.Header)}
	}
	if !stop() {
		return nil, ctx.Err()
	}
	if reader.Buffered() > 0 {
		return &bufferedConn{Conn: conn, reader: reader}, nil
	}
	return conn, nil
}

// openConn hands the SOCKS client the connection already made to the proxy.
type openConn struct{ conn net.Conn }

func (o openConn) Dial(string, string) (net.Conn, error) { return o.conn, nil }

func (o openConn) DialContext(context.Context, string, string) (net.Conn, error) { return o.conn, nil }

// bufferedConn keeps bytes that arrived together with the proxy's answer.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
