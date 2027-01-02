package scraper

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBrowserRefusesPrivateAddresses(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "<html><body><article>"+strings.Repeat("private text ", 40)+"</article></body></html>")
	}))
	defer srv.Close()
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}

	strict := NewPipeline(PipelineConfig{})
	defer strict.Close()
	for _, raw := range []bool{false, true} {
		res, err := strict.scrapeBrowser(context.Background(), srv.URL, 5000, raw)
		if res != nil || !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("raw=%v: result %v, err %v", raw, res, err)
		}
	}
	if links := strict.ExtractLinks(context.Background(), srv.URL); links != nil {
		t.Fatalf("links from a private page: %v", links)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the private server got %d requests", n)
	}

	// A redirect is checked too. Private addresses are allowed here so the first
	// hop loads, and the metadata address stays blocked regardless.
	open := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	if res, err := open.scrapeBrowser(context.Background(), srv.URL+"/redirect", 5000, false); res != nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("redirect: result %v, err %v", res, err)
	}
}

func TestBrowserSaysWhyAScriptedNavigationFailed(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<html><body>"+longArticle+`<script>location.href = "http://169.254.169.254/latest"</script></body></html>`)
	}))
	defer srv.Close()
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	defer p.Close()
	for range 3 {
		if res, err := p.scrapeBrowser(context.Background(), srv.URL, 5000, false); res != nil || !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("result %v, err %v", res, err)
		}
	}
}
