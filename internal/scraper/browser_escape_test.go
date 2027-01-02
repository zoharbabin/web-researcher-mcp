package scraper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

// A fake proxy serves the page and records every request for a blocked host, so
// anything that slips past the page guard is seen.
func TestBrowserRequestsCannotEscapeTheGuard(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	const blocked = "http://metadata.azure.com/"
	body := "<article>" + strings.Repeat("<p>ordinary public text for the reader to extract.</p>", 10) + "</article>"
	pages := map[string]string{
		"/bad-url": body + `<img src="/%zz"><img src="http://%zz/x">`,
		"/popup": body + `<script>window.open("` + blocked + `popup");
			setTimeout(function(){window.open("` + blocked + `popup-late")}, 100)</script>` +
			`<form id="f" method="post" target="_blank" action="` + blocked + `form"></form><script>document.getElementById("f").submit()</script>`,
		"/shared-worker":  body + `<script>try { new SharedWorker("/worker.js") } catch (e) {}</script>`,
		"/service-worker": body + `<script>if (navigator.serviceWorker) navigator.serviceWorker.register("/worker.js")</script>`,
		"/leaving": body + `<script>setInterval(function(){fetch("` + blocked + `loop",{mode:"no-cors"}).catch(function(){})}, 20);
			addEventListener("pagehide", function(){navigator.sendBeacon("` + blocked + `beacon","x");
			fetch("` + blocked + `keepalive",{keepalive:true,mode:"no-cors"}).catch(function(){})})</script>`,
		"/frame": body + `<iframe src="` + blocked + `frame"></iframe><a href="http://site.test/a">a</a>`,
	}
	var mu sync.Mutex
	var escaped []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "metadata.azure.com":
			mu.Lock()
			escaped = append(escaped, r.Method+" "+r.URL.Path)
			mu.Unlock()
		case r.Host == "site.test" && r.URL.Path == "/worker.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `fetch("`+blocked+`worker",{mode:"no-cors"}).catch(function(){})`)
		case r.Host == "site.test":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>"+pages[r.URL.Path]+"</body></html>")
		}
	}))
	defer proxy.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return proxy.URL
		}
		return ""
	}})
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()

	for path := range pages {
		res, err := p.scrapeBrowser(context.Background(), "http://site.test"+path, 5000, false)
		if res == nil || err != nil {
			t.Errorf("%s: the page itself was not read: %v, %v", path, res, err)
		}
	}
	if links := p.ExtractLinks(context.Background(), "http://site.test/frame"); len(links) != 1 {
		t.Errorf("one blocked frame lost the page's links: %v", links)
	}
	time.Sleep(2 * time.Second) // let anything left running show itself
	mu.Lock()
	defer mu.Unlock()
	if len(escaped) > 0 {
		t.Errorf("%d requests reached the blocked host, first: %v", len(escaped), escaped[:min(len(escaped), 10)])
	}
}
