package scraper

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/launcher/flags"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
)

// identityPage writes what the page, its worker and the request headers say
// about the browser.
func identityPage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/w.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(`onmessage=()=>postMessage(navigator.userAgent)`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main><p id="h">header: ` + r.UserAgent() + `</p><p id="p"></p><p id="w"></p>
<p>` + strings.Repeat("Enough readable text for the extractor to keep this page. ", 10) + `</p></main><script>
document.getElementById('p').textContent='page: '+navigator.userAgent;
const x=new Worker('/w.js');x.onmessage=e=>{document.getElementById('w').textContent='worker: '+e.data};x.postMessage(1);
</script></body></html>`))
	}
}

// The browser tier reports its own version and operating system, to the server,
// the page and the page's workers, and runs as the probe decided.
func TestBrowserReportsItsRealIdentity(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	ts := httptest.NewServer(identityPage())
	defer ts.Close()

	noSandbox := os.Getenv("CI") != "" && runtime.GOOS == "linux"
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, ChromeNoSandbox: noSandbox})
	res, err := p.scrapeBrowser(context.Background(), ts.URL, 20000, false)
	if err != nil {
		t.Fatal(err)
	}
	v, err := pool.browser.Version()
	if err != nil {
		t.Fatal(err)
	}
	major := strings.SplitN(v.Product[strings.Index(v.Product, "/")+1:], ".", 2)[0]
	for _, who := range []string{"header: ", "page: ", "worker: "} {
		i := strings.Index(res.Content, who)
		if i < 0 {
			t.Fatalf("no %q line in:\n%s", who, res.Content)
		}
		line := strings.SplitN(res.Content[i:], "\n", 2)[0]
		if !strings.Contains(line, "Chrome/"+major+".") || strings.Contains(line, "Headless") {
			t.Errorf("%s does not match engine %s", line, v.Product)
		}
	}
	if runtime.GOOS != "linux" && pool.launcher.Has(flags.NoSandbox) {
		t.Error("browser tier started without the sandbox")
	}
}

func TestBrowserHonorsNoSandbox(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	bp := getBrowserPool("", true, nil, 1, 0)
	if bp.browser == nil {
		t.Fatal(bp.initErr)
	}
	if !bp.launcher.Has(flags.NoSandbox) {
		t.Error("CHROME_NO_SANDBOX not honored by the browser tier")
	}
}

// Reddit's block notice, as the Jina reader returns it, must not count as the
// page: the pipeline goes on to the browser.
func TestReaderBlockNoticeReachesTheBrowser(t *testing.T) {
	skipIfNoChrome(t)
	resetPool(t)
	// Only a browser that runs the script sees the posts.
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><main id="m"></main><script>
document.getElementById('m').innerHTML='<p>'+'A post only the browser can see. '.repeat(20)+'</p>';</script></body></html>`))
	}))
	defer page.Close()
	reader := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"content":"You've been blocked by network security.\n\nTo continue, log in to your Reddit account or use your developer token. If you think you've been blocked by mistake, file a ticket below and we'll look into it."}}`))
	}))
	defer reader.Close()
	withJinaEndpoint(t, reader.URL+"/")

	noSandbox := os.Getenv("CI") != "" && runtime.GOOS == "linux"
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, ChromeNoSandbox: noSandbox})
	res, err := p.Scrape(context.Background(), page.URL, 20000)
	if err != nil {
		t.Fatal(err)
	}
	if res.Tier != "browser" || !strings.Contains(res.Content, "only the browser can see") {
		t.Fatalf("tier %q, content %.200q", res.Tier, res.Content)
	}
}

// With no browser yet, a page only a browser can read is "not ready", not
// "blocked": the next try has one.
func TestMissingBrowserIsNotABlock(t *testing.T) {
	resetPool(t)
	orig := chrome.Installed
	t.Cleanup(func() { chrome.Installed = orig })
	chrome.Installed = func() string { return "" }

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer page.Close()
	// The zero Store has nowhere to download to, so nothing touches the network.
	p := NewPipeline(PipelineConfig{AllowPrivateIPs: true, BrowserStore: &chrome.Store{}})
	_, err := p.Scrape(context.Background(), page.URL, 20000)

	var se *ScrapeError
	if !errors.As(err, &se) || se.Kind != ErrBrowser || !errors.Is(err, chrome.ErrDownloading) {
		t.Fatalf("err = %v", err)
	}
}
