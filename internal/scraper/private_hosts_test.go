package scraper

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// listPrivate sets ALLOW_PRIVATE_HOSTS for one test. Such tests do not run in
// parallel: the list is process-wide.
func listPrivate(t *testing.T, entries ...string) {
	t.Helper()
	if err := SetPrivateHosts(entries); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetPrivateHosts(nil) })
}

func TestPrivateHostEntries(t *testing.T) {
	listPrivate(t, "Wiki.Corp.Example.", "*.intranet.example", "*.corp", "10.1.2.3", "[fd12::5]", "forum", "${user_config.ALLOW_PRIVATE_HOSTS}", " ")
	for host, want := range map[string]bool{
		"wiki.corp.example": true, "WIKI.corp.example.": true, "kb.intranet.example": true, "a.b.intranet.example": true,
		"git.corp": true, "10.1.2.3": true, "fd12::5": true, "forum": true,
		"intranet.example": false, "evilintranet.example": false, "corp.example": false, "x.wiki.corp.example": false,
		"10.1.2.4": false, "forum.example.com": false, "": false,
	} {
		if got := isPrivateHost(host); got != want {
			t.Errorf("isPrivateHost(%q) = %v, want %v", host, got, want)
		}
	}
	for _, bad := range []string{
		"*", "*.", "*.com", "*.example", "http://wiki", "wiki/path", "wiki:8080", "a b", "*.10.0.0.1",
		"169.254.169.254", "fe80::1", "0.0.0.0", "100.100.100.200", "fd00:ec2::254", "2130706433",
		"metadata.google.internal", "api.svc.cluster.local",
	} {
		if err := SetPrivateHosts([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if !isPrivateHost("forum") {
		t.Error("a rejected list replaced the working one")
	}
}

func TestListedHostOpensAndNothingElse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><article>"+strings.Repeat("internal page ", 40)+"</article></body></html>")
	}))
	defer srv.Close()
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	p := NewPipeline(PipelineConfig{ChromePath: chromeDisabled})
	defer p.Close()
	before := p.PolicyTag()
	// Default settings have a tag too, so that a cache entry from a version
	// without tags, written under any settings, is not read back.
	if before == "" {
		t.Error("default settings have no cache tag")
	}
	if _, err := p.Scrape(context.Background(), byName, 5000); err == nil {
		t.Fatal("a private host was read without being listed")
	}
	listPrivate(t, "localhost")
	res, err := p.Scrape(context.Background(), byName, 5000)
	if err != nil || !strings.Contains(res.Content, "internal page") {
		t.Fatalf("listed host: %v %+v", err, res)
	}
	// Listing a name opens that name only, not the address behind it.
	if _, err := p.Scrape(context.Background(), srv.URL, 5000); err == nil {
		t.Fatal("the unlisted address was read")
	}
	if p.PolicyTag() == before {
		t.Error("the cache tag did not change with the list")
	}
	if !chromeAvailable() {
		return
	}
	browser := NewPipeline(PipelineConfig{})
	defer browser.Close()
	if res, err := browser.scrapeBrowser(context.Background(), byName, 5000, false); err != nil || !strings.Contains(res.Content, "internal page") {
		t.Fatalf("browser, listed host: %v %+v", err, res)
	}
}

func TestListedHostRules(t *testing.T) {
	ctx := context.Background()
	listPrivate(t, "localhost", "forum", "wiki.invalid")
	for _, ip := range []string{"169.254.169.254", "fe80::1", "100.100.100.200", "fd00:ec2::23", "fd20:ce::254", "64:ff9b::a9fe:a9fe"} {
		if addressAllowed(ctx, "forum", net.ParseIP(ip), false) {
			t.Errorf("a listed host reached %s", ip)
		}
	}
	if !addressAllowed(ctx, "forum", net.ParseIP("10.0.0.5"), false) {
		t.Error("a listed host was refused its private address")
	}
	// Through a proxy, a listed name the machine cannot resolve is left to it.
	for _, host := range []string{"forum", "wiki.invalid"} {
		if err := checkTarget(ctx, host, false, true); err != nil && !errors.Is(err, ErrSSRFBlocked) {
			t.Errorf("proxied %s: %v", host, err)
		}
	}
	if err := checkTarget(ctx, "other.invalid.internal", false, true); !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("unlisted internal name through a proxy: %v", err)
	}
	// NAT64 spells an IPv4 address in IPv6.
	for ip, private := range map[string]bool{"64:ff9b::a9fe:a9fe": true, "64:ff9b::a00:1": true, "64:ff9b::808:808": false} {
		if got := isPrivateIP(net.ParseIP(ip)); got != private {
			t.Errorf("isPrivateIP(%s) = %v", ip, got)
		}
	}
	// A listed site is never named to a third party.
	if err := checkCloudProxyTarget(ctx, "https://wiki.invalid/page"); err == nil {
		t.Error("listed host handed to a cloud proxy")
	}
	if err := checkArchiveTarget(ctx, "https://wiki.invalid/page"); err == nil {
		t.Error("listed host handed to the Internet Archive")
	}
}

func TestPrivateHostHint(t *testing.T) {
	refusal := validationError("", "", ErrSSRFBlocked, ErrSSRFBlocked.Error())
	for url, want := range map[string]bool{
		"http://127.0.0.1/x": true, "http://10.0.0.8/": true, "http://localhost:9/": true,
		"http://169.254.169.254/": false, "http://metadata.google.internal/": false, "http://8.8.8.8/": false,
	} {
		if got := PrivateHostHint(url, refusal) != ""; got != want {
			t.Errorf("hint for %s = %v, want %v", url, got, want)
		}
	}
	if PrivateHostHint("http://127.0.0.1/", validationError("", "", nil, "unsupported URL scheme")) != "" {
		t.Error("hint on an unrelated refusal")
	}
}

// A scrape that starts on a public address hands every tier and extractor a
// context that is closed to listed hosts. One that starts on a listed host
// keeps them open.
func TestScrapeFromAPublicAddressStaysPublic(t *testing.T) {
	listPrivate(t, "wiki.corp.example")
	p := NewPipeline(PipelineConfig{ChromePath: chromeDisabled})
	defer p.Close()
	for start, want := range map[string]bool{
		"https://public.example/page":    false,
		"https://wiki.corp.example/page": true,
	} {
		var open bool
		_, _ = p.withTotalDeadline(context.Background(), start, func(ctx context.Context) (*ScrapeResult, error) {
			open = privateHostsOpen(ctx, "wiki.corp.example")
			return &ScrapeResult{}, nil
		})
		if open != want {
			t.Errorf("a scrape of %s: listed hosts open = %v, want %v", start, open, want)
		}
	}
}
