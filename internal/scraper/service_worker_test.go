package scraper

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

// Where the browser signs in to the machine's proxy by itself, a service
// worker's requests are not paused with its page's. None is registered there,
// by the page or by a frame in another process, and one that a saved profile
// already holds is passed by and never starts.
func TestSignInRouteRunsNoServiceWorkers(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	testDNS(t, func(string) (net.IP, time.Duration) { return net.ParseIP("93.184.216.34"), 0 })
	var mu sync.Mutex
	var seen []string
	saw := func(part string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, request := range seen {
			if strings.Contains("|"+request+"|", part) {
				return true
			}
		}
		return false
	}
	register := `<script>navigator.serviceWorker.register("/sw.js")</script>`
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+r.URL.Path)
		mu.Unlock()
		switch r.Host + r.URL.Path {
		case "sw.test/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>"+longArticle+register+`<iframe src="http://frame.test/"></iframe></body></html>`)
		case "frame.test/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>"+register+"</body></html>")
		case "sw.test/sw.js", "frame.test/sw.js":
			// A worker asks for a private address when it starts, when it is
			// installed, and for every load of its page.
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `fetch("http://10.8.8.8/start").catch(function(){});
self.addEventListener("install", function(){ self.skipWaiting(); fetch("http://10.8.8.9/install").catch(function(){}); });
self.addEventListener("activate", function(e){ e.waitUntil(clients.claim()); });
self.addEventListener("fetch", function(){ fetch("http://10.8.8.7/load").catch(function(){}); });`)
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer proxy.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" || k == "HTTPS_PROXY" {
			return proxy.URL
		}
		return ""
	}})
	p := NewPipeline(PipelineConfig{ChromePath: chromeDisabled})
	defer p.Close()

	// A browser of the test's own: service workers need a secure context,
	// which a plain-http test site is only by this flag.
	addr := strings.TrimPrefix(proxy.URL, "http://")
	open := func(dir string, guarded bool) {
		mu.Lock()
		seen = nil
		mu.Unlock()
		// A process for each site, as in the real browser: the frame is
		// then a target of its own.
		l := launcher.New().Bin(chrome.Installed()).HeadlessNew(true).Set("no-sandbox").UserDataDir(dir).
			Delete("disable-site-isolation-trials").Set("disable-features", "TranslateUI").Set("site-per-process").
			Set("unsafely-treat-insecure-origin-as-secure", "http://sw.test,http://frame.test").
			Set("proxy-server", "http="+addr+";https="+addr).Set("proxy-bypass-list", "<-loopback>")
		control, err := l.Launch()
		if err != nil {
			t.Fatal(err)
		}
		defer l.Kill()
		browser := rod.New().ControlURL(control)
		if err := browser.Connect(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = browser.Close() }()
		page, err := browser.Page(proto.TargetCreateTarget{URL: "about:blank"})
		if err != nil {
			t.Fatal(err)
		}
		if guarded {
			guard, err := p.guardPage(context.Background(), page, scopeRoute{upstream: proxy.URL})
			if err != nil {
				t.Fatal(err)
			}
			defer guard.close()
		}
		if err := page.Timeout(15 * time.Second).Navigate("http://sw.test/"); err != nil {
			t.Fatalf("the page did not load: %v", err)
		}
		// Time for a worker to start and ask.
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
			if !guarded && saw("10.8.8.8/start") && saw("frame.test/sw.js") {
				break
			}
			if guarded && time.Until(deadline) < 5*time.Second {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// Without the guard the workers run, so the checks below mean something,
	// and the profile now holds them.
	profile := t.TempDir()
	open(profile, false)
	if !saw("10.8.8.8/start") || !saw("frame.test/sw.js") {
		t.Fatalf("the workers did not run without the guard, so nothing is proven: %v", seen)
	}
	for name, dir := range map[string]string{"a profile that holds workers": profile, "a new profile": t.TempDir()} {
		open(dir, true)
		if !saw("|sw.test/|") || !saw("|frame.test/|") {
			t.Errorf("%s: the page and its frame did not load: %v", name, seen)
		}
		if saw("10.8.8.") {
			t.Errorf("%s: a service worker reached a private address: %v", name, seen)
		}
		if dir != profile && saw("/sw.js") {
			t.Errorf("%s: a service worker was registered: %v", name, seen)
		}
	}
}
