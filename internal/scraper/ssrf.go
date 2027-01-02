package scraper

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

var ErrSSRFBlocked = errors.New("ssrf: request blocked (private IP or blocked hostname)")

// blockedHostnames lists cloud-provider link-local metadata endpoints and
// in-cluster service hostnames that must never be reachable via user-supplied
// URLs. Entries are matched case-insensitively as an exact hostname or as a
// dot-bounded suffix (see isBlockedHostname), so "kubernetes.default.svc"
// matches itself and "*.svc.cluster.local" matches any in-cluster service.
var blockedHostnames = []string{
	"metadata.google.internal",
	"metadata.azure.com",
	"metadata.tencentyun.com",
	"169.254.169.254", // AWS / Azure / GCP / DigitalOcean / OpenStack link-local
	"192.0.0.192",     // Oracle Cloud metadata
	"100.100.100.200", // Alibaba Cloud metadata
	"instance-data",
	"kubernetes.default.svc",
	"svc.cluster.local",
}

// maxRedirects bounds every scraper HTTP client's auto-followed redirect
// chain — shared by the plain SSRF-safe client here and the stealth tier's
// browser-header client (stealth.go), so the two never drift to different
// caps. 10 (rather than the previous 5) accommodates multi-hop cookie/IDP
// consent-handshake redirect chains some publishers use (e.g. nature.com's
// "grover" cookie-authorization dance can take 6-7 hops before landing on the
// real page, #631) while still bounding an actual redirect loop.
const maxRedirects = 10

func NewSSRFSafeClient(allowPrivate bool) *http.Client {
	return NewSSRFSafeClientWithTimeout(allowPrivate, 30*time.Second)
}

// NewSSRFSafeClientWithTimeout is NewSSRFSafeClient with a caller-chosen
// timeout, for upstreams whose observed latency (e.g. Wayback CDX under load)
// regularly exceeds the 30s default.
func NewSSRFSafeClientWithTimeout(allowPrivate bool, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: newSSRFSafeTransport(allowPrivate, &http.Transport{
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 10,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		}),
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("too many redirects")
			}
			// From the hop before, not the first: a listed site that sends the
			// request to a public one does not lend that one its reach.
			if leadsInward(via[len(via)-1].URL, req.URL, allowPrivate) {
				return ErrSSRFBlocked
			}
			return nil
		},
	}
}

// newSSRFSafeTransport follows the machine's network settings (internal/netenv)
// with SSRF rules on both routes: direct connections are checked at dial time,
// and proxied targets before they reach the proxy.
func newSSRFSafeTransport(allowPrivate bool, base *http.Transport) *netenv.Transport {
	return netenv.NewTransport(netenv.TransportOptions{
		Base: base,
		Dial: ssrfDial(allowPrivate),
		// The rule that closes listed hosts to work that started elsewhere.
		Check: func(ctx context.Context, u *url.URL) error {
			if host := u.Hostname(); !allowPrivate && isPrivateHost(host) && !privateHostsOpen(ctx, host) {
				return ErrSSRFBlocked
			}
			return nil
		},
		CheckProxied: func(ctx context.Context, u *url.URL) error {
			return checkTarget(ctx, u.Hostname(), allowPrivate, true)
		},
	})
}

func ssrfDial(allowPrivate bool) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}

		if isBlockedHostname(host) {
			return nil, ErrSSRFBlocked
		}

		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}

		if len(ips) == 0 {
			return nil, fmt.Errorf("no IP addresses found for %s", host)
		}

		for _, ip := range ips {
			if !addressAllowed(ctx, host, ip.IP, allowPrivate) {
				return nil, ErrSSRFBlocked
			}
		}

		// Connect to the checked addresses directly (prevents DNS rebinding).
		// Each is tried in turn: a tunnel often leaves some of them unroutable.
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		var firstErr error
		for _, ip := range ips {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = err
			}
			if ctx.Err() != nil {
				break
			}
		}
		return nil, firstErr
	}
}

// isStandInIP reports a tunnel client's placeholder answer for a public name.
// An address written into the URL itself never counts.
func isStandInIP(ctx context.Context, host string, ip net.IP) bool {
	return net.ParseIP(host) == nil && !nonPublicName(host) && netenv.IsSyntheticIP(ip) && netenv.Default().SyntheticDNS(ctx)
}

// validateTarget checks a host that the browser will dial.
func validateTarget(ctx context.Context, host string, allowPrivate bool) error {
	return checkTarget(ctx, host, allowPrivate, netenv.Default().Proxied(host))
}

// proxiedURL reports whether the browser's request for u goes to a proxy
// first. It is asked for u itself where the settings can tell URLs of one
// host apart (scheme, port, and for plain HTTP the path).
func proxiedURL(u *url.URL) bool {
	if u.Scheme == "http" || u.Scheme == "https" {
		return netenv.Default().ProxiedURL(u)
	}
	return netenv.Default().Proxied(u.Hostname())
}

// hostRoute is a host and how the browser's requests for it leave: to a proxy
// first, or to one only after a direct connection fails.
type hostRoute struct {
	host    string
	proxied bool
	later   bool
}

// routeOf is the route of the browser's request for u.
func routeOf(u *url.URL) hostRoute {
	r := hostRoute{host: u.Hostname(), proxied: proxiedURL(u)}
	if !r.proxied && (u.Scheme == "http" || u.Scheme == "https") {
		r.later = netenv.Default().MayProxy(u)
	}
	return r
}

// check is checkTarget for the route. Where a proxy comes after a direct
// connection, a name this machine cannot resolve is left to that proxy: the
// filtering proxy tries each route in turn and checks the name again there.
// A refusal stands.
func (r hostRoute) check(ctx context.Context, allowPrivate bool) error {
	err := checkTarget(ctx, r.host, allowPrivate, r.proxied)
	if err == nil || !r.later || errors.Is(err, ErrSSRFBlocked) {
		return err
	}
	return checkTarget(ctx, r.host, allowPrivate, true)
}

// validateURLTarget is validateTarget for a URL the browser will request.
func validateURLTarget(ctx context.Context, u *url.URL, allowPrivate bool) error {
	return routeOf(u).check(ctx, allowPrivate)
}

// ValidateTarget is validateTarget for callers that drive a browser themselves.
func ValidateTarget(ctx context.Context, host string, allowPrivate bool) error {
	return validateTarget(ctx, host, allowPrivate)
}

// checkTarget checks a host that something else will dial. Behind a proxy,
// public names often do not resolve locally, so such a name is left for the
// proxy to resolve.
func checkTarget(ctx context.Context, host string, allowPrivate, proxied bool) error {
	// Judge the name as the proxy or browser will read it, not as it is spelled.
	host, ok := netenv.CanonicalHost(host)
	if !ok || isBlockedHostname(host) {
		return ErrSSRFBlocked
	}
	// The proxy may read a name differently from this machine's resolver
	// ("0177.0.0.1", a single label), so such names never go through it unless
	// the user listed them.
	trusted := privateHostsOpen(ctx, host)
	// A listed name asked for by a public page is refused here: through a proxy
	// it may not even resolve locally.
	if !allowPrivate && !trusted && isPrivateHost(host) {
		return ErrSSRFBlocked
	}
	if proxied && !allowPrivate && !trusted && nonPublicName(host) {
		return ErrSSRFBlocked
	}
	var ips []net.IPAddr
	var err error
	switch {
	case !proxied:
		ips, err = net.DefaultResolver.LookupIPAddr(ctx, host)
	case unanswered.has(host):
		err = errNoReply
	default:
		ips, err = lookupBriefly(ctx, host)
	}
	if err != nil || len(ips) == 0 {
		if proxied && (trusted || !nonPublicName(host)) {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("no IP addresses found for %s", host)
		}
		return err
	}
	for _, ip := range ips {
		if !addressAllowed(ctx, host, ip.IP, allowPrivate) {
			return ErrSSRFBlocked
		}
	}
	return nil
}

// Some proxied networks never answer for public names, so lookupBriefly does
// not wait long, and not again for the same name. The lookup itself goes on:
// a name that does get an answer, however late, is looked up again next time,
// so a slow answer cannot stand in for a missing one.
var (
	dnsWait    = 2 * time.Second
	dnsGiveUp  = 10 * time.Second
	errNoReply = errors.New("no answer from DNS")
)

func lookupBriefly(ctx context.Context, host string) ([]net.IPAddr, error) {
	type answer struct {
		ips []net.IPAddr
		err error
	}
	done := make(chan answer, 1)
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), dnsGiveUp)
	resolver, quiet := net.DefaultResolver, unanswered
	go func() {
		defer cancel()
		ips, err := resolver.LookupIPAddr(lookup, host)
		var dnsErr *net.DNSError
		answered := err == nil || (errors.As(err, &dnsErr) && dnsErr.IsNotFound)
		done <- answer{ips, err}
		if answered {
			quiet.drop(host)
		}
	}()
	wait := time.NewTimer(dnsWait)
	defer wait.Stop()
	select {
	case a := <-done:
		return a.ips, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-wait.C:
	}
	quiet.add(host)
	select {
	case a := <-done: // it answered just now
		quiet.drop(host)
		return a.ips, a.err
	default:
		return nil, errNoReply
	}
}

// unanswered holds names this machine's DNS gave no answer for in time, while
// their requests go through a proxy that resolves them itself.
var unanswered = &quietNames{until: map[string]time.Time{}}

type quietNames struct {
	mu    sync.Mutex
	gen   uint64 // the network settings the entries belong to
	until map[string]time.Time
}

func (q *quietNames) has(host string) bool {
	gen := netenv.Default().Generation()
	q.mu.Lock()
	defer q.mu.Unlock()
	if gen != q.gen {
		return false
	}
	return time.Now().Before(q.until[host])
}

func (q *quietNames) drop(host string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.until, host)
}

func (q *quietNames) add(host string) {
	gen := netenv.Default().Generation()
	q.mu.Lock()
	defer q.mu.Unlock()
	if gen != q.gen || len(q.until) >= 1000 {
		clear(q.until)
		q.gen = gen
	}
	q.until[host] = time.Now().Add(time.Minute)
}

// nonPublicName reports a name that cannot be a public host: one label, a
// suffix reserved for internal use, or a non-canonical IPv4 literal.
func nonPublicName(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	// Browsers and remote services read these as ".", and a trailing dot is the
	// same host: "127.0.0.1." and "wiki." must not dodge the checks below.
	host = strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(host)
	host = strings.TrimSuffix(host, ".")
	if host == "localhost" {
		return true
	}
	if net.ParseIP(host) != nil {
		return false
	}
	if !strings.Contains(host, ".") || numericLastLabel(host) {
		return true
	}
	for _, suffix := range nonPublicNameSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// isBlockedHostname reports whether host matches a blocked metadata/in-cluster
// endpoint. Matching is case-insensitive and either exact or dot-bounded suffix:
// "svc.cluster.local" matches "foo.svc.cluster.local" but NOT
// "svc.cluster.local.evil.com" (the latter is a different registrable domain).
func isBlockedHostname(host string) bool {
	hostLower := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, blocked := range blockedHostnames {
		if hostLower == blocked || strings.HasSuffix(hostLower, "."+blocked) {
			return true
		}
	}
	return false
}

// embeddedIPv4 returns the IPv4 address a NAT64 address stands for, else ip.
func embeddedIPv4(ip net.IP) net.IP {
	if v6 := ip.To16(); v6 != nil && ip.To4() == nil && nat64Prefix.Contains(v6) {
		return net.IPv4(v6[12], v6[13], v6[14], v6[15])
	}
	return ip
}

var nat64Prefix = mustParseCIDR("64:ff9b::/96")

func isPrivateIP(ip net.IP) bool {
	ip = embeddedIPv4(ip)
	privateRanges := []struct {
		network *net.IPNet
	}{
		{mustParseCIDR("127.0.0.0/8")},
		{mustParseCIDR("10.0.0.0/8")},
		{mustParseCIDR("172.16.0.0/12")},
		{mustParseCIDR("192.168.0.0/16")},
		{mustParseCIDR("169.254.0.0/16")},
		{mustParseCIDR("100.64.0.0/10")},
		{mustParseCIDR("0.0.0.0/8")},
		{mustParseCIDR("192.0.0.0/24")},
		{mustParseCIDR("192.0.2.0/24")},
		{mustParseCIDR("198.51.100.0/24")},
		{mustParseCIDR("203.0.113.0/24")},
		{mustParseCIDR("198.18.0.0/15")},
		{mustParseCIDR("224.0.0.0/4")},
		{mustParseCIDR("240.0.0.0/4")},
	}

	ip4 := ip.To4()
	if ip4 != nil {
		for _, r := range privateRanges {
			if r.network.Contains(ip4) {
				return true
			}
		}
		return false
	}

	// IPv6 checks
	ipv6Ranges := []struct {
		network *net.IPNet
	}{
		{mustParseCIDR("::1/128")},
		{mustParseCIDR("fc00::/7")},
		{mustParseCIDR("fe80::/10")},
		{mustParseCIDR("ff00::/8")},
		{mustParseCIDR("::/128")},
		{mustParseCIDR("64:ff9b:1::/48")}, // NAT64 for local use
	}

	for _, r := range ipv6Ranges {
		if r.network.Contains(ip) {
			return true
		}
	}

	// Check IPv4-mapped IPv6
	if ip4mapped := ip.To4(); ip4mapped != nil {
		for _, r := range privateRanges {
			if r.network.Contains(ip4mapped) {
				return true
			}
		}
	}

	return false
}

// mustParseCIDR parses a constant CIDR string at package-init time and panics
// on error. Contract: callers MUST pass only compile-time-constant CIDR
// literals (never user input), so a panic here means a programmer typo, not a
// runtime/request-path failure. Validated by TestPrivateRangesParse.
func mustParseCIDR(s string) *net.IPNet {
	_, network, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return network
}

// ValidateHost applies the dial-time SSRF rules ahead of time: it fails when
// host is a blocked metadata name, resolves to nothing, or (unless allowPrivate)
// resolves to any private address. Callers use it before handing a host to
// something that dials on its own, such as a browser (see issue #241).
func ValidateHost(ctx context.Context, host string, allowPrivate bool) error {
	host = strings.Trim(host, "[]")
	if isBlockedHostname(host) {
		return ErrSSRFBlocked
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IP addresses found for %s", host)
	}
	for _, ip := range ips {
		if !allowPrivate && isPrivateIP(ip.IP) {
			return ErrSSRFBlocked
		}
	}
	return nil
}

// guardCloudProxy is a package var so the package's own tests, which point the
// pipeline at loopback httptest servers, can stub it (see TestMain in
// jina_test.go) the same way they redirect JinaReaderURL. Production always
// runs checkCloudProxyTarget.
var guardCloudProxy = checkCloudProxyTarget

// checkCloudProxyTarget refuses to hand pageURL to a cloud extraction proxy (Jina,
// Exa) unless its host resolves only to public addresses. Those tiers never dial
// the target themselves, so the SSRF-safe client cannot protect them; without
// this check a private or internal URL would be sent to a third party. It
// ignores ALLOW_PRIVATE_IPS: that setting permits local fetches, not disclosing
// internal URLs to an external service.
func checkCloudProxyTarget(ctx context.Context, pageURL string) error {
	u, err := url.Parse(pageURL)
	if err != nil || u.Hostname() == "" {
		return contentError(pageURL, "not sent to a cloud proxy: invalid URL")
	}
	// A listed internal site is never disclosed, whatever it resolves to.
	if isPrivateHost(u.Hostname()) {
		return contentError(pageURL, "not sent to a cloud proxy: target is a private host")
	}
	if err := ValidateHost(ctx, u.Hostname(), false); err != nil {
		if errors.Is(err, ErrSSRFBlocked) {
			// A skip, not a denial: the direct tiers report the SSRF refusal at
			// dial time, and a private target that fails otherwise (403, 429, ...)
			// must keep its own error kind.
			return contentError(pageURL, "not sent to a cloud proxy: target is not a public host")
		}
		return networkError(pageURL, "", err)
	}
	return nil
}

// GuardArchiveTarget decides whether a URL may be handed to the Internet Archive
// (Save Page Now and the Wayback availability lookup). Tests that target
// loopback httptest servers replace it, as they do JinaReaderURL; production
// always runs checkArchiveTarget.
var GuardArchiveTarget = checkArchiveTarget

// nonPublicNameSuffixes are DNS suffixes reserved for local or internal use.
var nonPublicNameSuffixes = []string{".localhost", ".internal", ".local", ".localdomain", ".lan", ".home.arpa"}

// checkArchiveTarget refuses to send pageURL to the Internet Archive unless its
// host could be a public one. The archive requests dial web.archive.org, not
// the target, so the SSRF-safe client never sees the target host and cannot
// protect it; without this check an internal URL would be handed to a third
// party. It ignores ALLOW_PRIVATE_IPS for the same reason as
// checkCloudProxyTarget. A host that does not resolve at all is allowed: a
// dead public site is exactly what a Wayback lookup is for.
func checkArchiveTarget(ctx context.Context, pageURL string) error {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || u.Hostname() == "" {
		return contentError(pageURL, "not sent to the Internet Archive: invalid URL")
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	host = strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(host)
	host = strings.TrimSuffix(host, ".")
	notPublic := contentError(pageURL, "not sent to the Internet Archive: target is not a public host")
	if nonPublicName(host) || isPrivateHost(host) {
		return notPublic
	}
	if err := ValidateHost(ctx, host, false); err != nil {
		switch {
		case errors.Is(err, ErrSSRFBlocked):
			return notPublic
		case isDNSNotFound(err):
			return nil
		}
		return networkError(pageURL, "", err)
	}
	return nil
}

// numericLastLabel reports whether the last DNS label is all digits or a hex
// number. No public TLD looks like that, so such a host is an IPv4 literal in a
// non-canonical form.
func numericLastLabel(host string) bool {
	label := host[strings.LastIndex(host, ".")+1:]
	if label == "" {
		return false
	}
	digits := label
	if strings.HasPrefix(label, "0x") {
		digits = label[2:]
		if digits == "" {
			return true
		}
	}
	for _, r := range digits {
		isHex := strings.HasPrefix(label, "0x") && (r >= 'a' && r <= 'f')
		if (r < '0' || r > '9') && !isHex {
			return false
		}
	}
	return true
}
