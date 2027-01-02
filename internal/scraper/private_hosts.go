package scraper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

// ALLOW_PRIVATE_HOSTS names the internal sites (a wiki, a forum) that may
// resolve to private addresses. Everything else private stays refused. Cloud
// metadata addresses stay refused even for a listed name.

type hostList struct {
	entries  []string // canonical, sorted
	exact    map[string]bool
	suffixes []string // ".corp.example"
}

var privateHosts atomic.Pointer[hostList]

// wildcardLabels are the one-label suffixes a wildcard may cover. Anything else
// needs two labels, so "*.com" cannot open every public name.
var wildcardLabels = []string{"corp", "internal", "intranet", "lan", "local", "localdomain", "localhost"}

// SetPrivateHosts replaces the ALLOW_PRIVATE_HOSTS list. An entry is a host
// name, an IP address or "*." followed by a domain. Nil clears the list. On an
// invalid entry the list is left unchanged.
func SetPrivateHosts(entries []string) error {
	l := &hostList{exact: map[string]bool{}}
	for _, entry := range entries {
		// A desktop bundle field left empty can arrive as its placeholder.
		if entry = strings.TrimSpace(entry); entry == "" || strings.HasPrefix(entry, "${") {
			continue
		}
		name, wildcard := strings.CutPrefix(entry, "*.")
		if ip := net.ParseIP(strings.Trim(name, "[]")); ip != nil {
			if wildcard || isMetadataAddress(ip) {
				return fmt.Errorf("ALLOW_PRIVATE_HOSTS: %q cannot be listed", entry)
			}
			l.exact[ip.String()] = true
			l.entries = append(l.entries, ip.String())
			continue
		}
		host, ok := netenv.CanonicalHost(name)
		if !ok || strings.ContainsAny(host, "/:*?#@ \t") || isBlockedHostname(host) ||
			(!strings.Contains(host, ".") && numericLastLabel(host)) {
			return fmt.Errorf("ALLOW_PRIVATE_HOSTS: %q is not a host name, IP address or *.domain", entry)
		}
		if !wildcard {
			l.exact[host] = true
			l.entries = append(l.entries, host)
			continue
		}
		if !strings.Contains(host, ".") && !slices.Contains(wildcardLabels, host) {
			return fmt.Errorf("ALLOW_PRIVATE_HOSTS: %q is too wide", entry)
		}
		l.suffixes = append(l.suffixes, "."+host)
		l.entries = append(l.entries, "*."+host)
	}
	slices.Sort(l.entries)
	privateHosts.Store(l)
	return nil
}

// isPrivateHost reports whether the user listed host.
func isPrivateHost(host string) bool {
	l := privateHosts.Load()
	if l == nil || len(l.entries) == 0 {
		return false
	}
	host, ok := netenv.CanonicalHost(host)
	if !ok {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return l.exact[ip.String()]
	}
	if l.exact[host] {
		return true
	}
	for _, suffix := range l.suffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// A listed host is open to work that starts on a listed host. A public page may
// not lead there, by redirect, frame, script or WebSocket: it would put internal
// content, or an internal request, under a stranger's control.

type publicOnly struct{}

// withoutPrivateHosts marks work that started on a public site.
func withoutPrivateHosts(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicOnly{}, true)
}

func privateHostsOpen(ctx context.Context, host string) bool {
	closed, _ := ctx.Value(publicOnly{}).(bool)
	return !closed && isPrivateHost(host)
}

// privateHostsOpenTo reports work that started on a listed host.
func privateHostsOpenTo(ctx context.Context) bool {
	closed, _ := ctx.Value(publicOnly{}).(bool)
	return !closed && privateHosts.Load() != nil && len(privateHosts.Load().entries) > 0
}

// FoundElsewhere marks work on a URL that the caller did not name: one found
// on a page, or in the answer of a public service. Such work cannot reach a
// listed host, since fetching the URL would count as starting there.
func FoundElsewhere(ctx context.Context) context.Context {
	return withoutPrivateHosts(ctx)
}

// ConfiguredService undoes FoundElsewhere for a request to an address the
// operator set up, such as the server's own search engine: that address was
// not found anywhere.
func ConfiguredService(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicOnly{}, false)
}

// errFoundLink marks the refusal of a URL on a listed host that the caller did
// not name.
var errFoundLink = errors.New("scraper: a link found elsewhere may not open a listed host")

// refuseFoundLink is that refusal, or nil.
func refuseFoundLink(ctx context.Context, rawURL string) *ScrapeError {
	closed, _ := ctx.Value(publicOnly{}).(bool)
	if !closed || !listedURL(rawURL) {
		return nil
	}
	return validationError(rawURL, "", fmt.Errorf("%w: %w", ErrSSRFBlocked, errFoundLink),
		"this internal site opens only to a URL the caller gives, not to a link found elsewhere")
}

// LeadsToListedHost reports a URL on a listed host that was found on a page
// or in a record from somewhere else.
func LeadsToListedHost(from, found string) bool {
	return listedURL(found) && !listedURL(from)
}

// ListedURL reports whether rawURL is on a host in ALLOW_PRIVATE_HOSTS.
func ListedURL(rawURL string) bool { return listedURL(rawURL) }

// listedURL reports whether rawURL is on a listed host.
func listedURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && isPrivateHost(u.Hostname())
}

// leadsInward reports a step from a public address to a listed host.
func leadsInward(from, to *url.URL, allowPrivate bool) bool {
	return !allowPrivate && isPrivateHost(to.Hostname()) && !isPrivateHost(from.Hostname())
}

// isMetadataAddress reports addresses that listing a host never opens.
func isMetadataAddress(ip net.IP) bool {
	ip = embeddedIPv4(ip)
	if ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, blocked := range blockedHostnames {
		if b := net.ParseIP(blocked); b != nil && b.Equal(ip) {
			return true
		}
	}
	// The IPv6 forms: AWS instance and pod credentials, and Google Cloud.
	for _, metadata := range []string{"fd00:ec2::254", "fd00:ec2::23", "fd20:ce::254"} {
		if ip.Equal(net.ParseIP(metadata)) {
			return true
		}
	}
	return false
}

// addressAllowed reports whether a connection to ip, reached under the name
// host, may be made.
func addressAllowed(ctx context.Context, host string, ip net.IP, allowPrivate bool) bool {
	switch {
	case allowPrivate:
		return true
	case isPrivateHost(host):
		// Whatever it resolves to: a tunnel client answers with a stand-in.
		return privateHostsOpen(ctx, host) && !isMetadataAddress(ip)
	}
	return !isPrivateIP(ip) || isStandInIP(ctx, host, ip)
}

// PrivateHostHint is the advice to add to a refusal of an internal site, or "".
func PrivateHostHint(rawURL string, se *ScrapeError) string {
	if se.Kind != ErrValidation || (!errors.Is(se, ErrSSRFBlocked) && !isSSRFDenial(se.Message)) {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	if errors.Is(se, errFoundLink) {
		return "It is one of the internal sites in ALLOW_PRIVATE_HOSTS. To read it, pass this URL to scrape_page."
	}
	host, ok := netenv.CanonicalHost(u.Hostname())
	if !ok || isBlockedHostname(host) || isPrivateHost(host) {
		return ""
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		ips, err = net.DefaultResolver.LookupIP(ctx, "ip", host)
	}
	private := err != nil && nonPublicName(host)
	for _, ip := range ips {
		if ip != nil && isMetadataAddress(ip) {
			return ""
		}
		private = private || ip != nil && isPrivateIP(ip)
	}
	if !private {
		return ""
	}
	return fmt.Sprintf("%s is on a private network. If it is an internal site you want read, add it to ALLOW_PRIVATE_HOSTS and restart the server.", host)
}

// PolicyTag changes when a setting that decides what may be read changes. Callers
// add it to cache keys, so an old refusal or page does not outlive the setting.
// Default settings have a tag too: an entry written before there were tags,
// under whatever settings were in force then, is not read back.
func (p *Pipeline) PolicyTag() string {
	if p == nil {
		return ""
	}
	var private []string
	if l := privateHosts.Load(); l != nil {
		private = l.entries
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%t|%q|%q", p.config.AllowPrivateIPs, private, p.config.AllowedDomains))
	return "|" + hex.EncodeToString(sum[:8])
}
