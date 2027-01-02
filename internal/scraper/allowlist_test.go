package scraper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// allowlistServers returns an allowed page (127.0.0.1) that sends the reader to
// a second server, reached as "localhost", which the allowlist does not name.
func allowlistServers(t *testing.T) (allowed string, outsideHits *atomic.Int32) {
	t.Helper()
	outsideHits = &atomic.Int32{}
	body := "<html><body><article>" + strings.Repeat("outside text ", 40) + "</article></body></html>"
	outside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outsideHits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(outside.Close)
	outsideURL := strings.Replace(outside.URL, "127.0.0.1", "localhost", 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/script":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body><p>"+strings.Repeat("inside text ", 40)+"</p><script>location.href='"+outsideURL+"'</script></body></html>")
		default:
			http.Redirect(w, r, outsideURL, http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, outsideHits
}

func TestAllowedDomainsHoldAcrossRedirects(t *testing.T) {
	for _, path := range []string{"/page", "/file.pdf"} {
		for _, raw := range []bool{false, true} {
			allowed, outside := allowlistServers(t)
			p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, AllowedDomains: []string{"127.0.0.1"}, ChromePath: chromeDisabled})
			var res *ScrapeResult
			var err error
			if raw {
				res, err = p.ScrapeRaw(context.Background(), allowed+path, 5000)
			} else {
				res, err = p.Scrape(context.Background(), allowed+path, 5000)
			}
			if err == nil || res != nil {
				t.Errorf("%s raw=%v: read a page outside the list: %+v", path, raw, res)
			} else if !strings.Contains(err.Error(), errDomainNotAllowed.Error()) {
				t.Errorf("%s raw=%v: error does not say why: %v", path, raw, err)
			}
			if n := outside.Load(); n != 0 {
				t.Errorf("%s raw=%v: the outside server got %d requests", path, raw, n)
			}
			p.Close()
		}
	}
}

func TestAllowedDomainsHoldInBrowser(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	for _, path := range []string{"/page", "/script"} {
		allowed, outside := allowlistServers(t)
		p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, AllowedDomains: []string{"127.0.0.1"}})
		res, err := p.scrapeBrowser(context.Background(), allowed+path, 5000, false)
		if res != nil && strings.Contains(res.Content, "outside text") {
			t.Errorf("%s: read a page outside the list (err %v)", path, err)
		}
		_ = p.ExtractLinks(context.Background(), allowed+path)
		if n := outside.Load(); n != 0 {
			t.Errorf("%s: the outside server got %d requests", path, n)
		}
		p.Close()
	}
}
