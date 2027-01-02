package scraper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A sandboxed frame must stay under the page's guard. In a process of its own,
// which is Chrome's default, the signed-in browser would not see its requests.
func TestProfileSandboxedFramesAreGuarded(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var offSite, ran atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		offSite.Add(1)
		_, _ = io.WriteString(w, "<html><body>another site</body></html>")
	}))
	defer other.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ran" {
			ran.Add(1)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		// The image is on the page's own site: it shows that the frame ran.
		_, _ = io.WriteString(w, "<html><body><article>"+strings.Repeat("<p>ordinary text for the reader to extract.</p>", 10)+"</article>"+
			`<iframe sandbox="allow-scripts" srcdoc='<img src="http://`+strings.Replace(r.Host, "127.0.0.1", "localhost", 1)+`/ran"><iframe src="`+other.URL+`/doc"></iframe><script>addEventListener("load",function(){location.href="`+other.URL+`/nav"})</script>'></iframe></body></html>`)
	}))
	defer site.Close()

	// The profile's site is "localhost". The other server, on 127.0.0.1, is
	// another site, which a signed-in page may not open as a document.
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true})
	defer p.Close()
	pageURL := strings.Replace(site.URL, "127.0.0.1", "localhost", 1)
	if _, err := p.ScrapeWithProfile(context.Background(), pageURL, 5000, ProfileSpec{Dir: t.TempDir(), Domain: "localhost"}); err != nil {
		t.Logf("scrape: %v", err) // stopping the scrape is fine too
	}
	time.Sleep(time.Second)
	if ran.Load() == 0 {
		t.Fatal("the sandboxed frame never ran, so the check below would prove nothing")
	}
	if n := offSite.Load(); n != 0 {
		t.Errorf("the sandboxed frame opened %d documents on another site", n)
	}
}
