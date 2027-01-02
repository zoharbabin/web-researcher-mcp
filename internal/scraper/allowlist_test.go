package scraper

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"

	"github.com/zoharbabin/web-researcher-mcp/internal/chrome"
	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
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

// The documents a frame loads later, and the frames inside it, stay on the list
// too. A worker on the page still runs.
func TestAllowedDomainsHoldInsideFrames(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Host+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		switch r.Host + r.URL.Path {
		case "listed.test/":
			_, _ = io.WriteString(w, "<html><body>"+longArticle+`<iframe src="http://frame.test/moves"></iframe><iframe src="http://frame.test/nests"></iframe>
<script>var w=new Worker(URL.createObjectURL(new Blob(['fetch("http://listed.test/data").then(function(){postMessage("WORKER-RAN")})'])));
w.onmessage=function(e){var p=document.createElement("p");p.textContent=e.data;document.querySelector("article").appendChild(p)}</script></body></html>`)
		case "frame.test/moves":
			_, _ = io.WriteString(w, `<html><body><script>location.href="http://outside.test/moved"</script></body></html>`)
		case "frame.test/nests":
			_, _ = io.WriteString(w, `<html><body><iframe src="http://outside.test/nested"></iframe></body></html>`)
		default:
			_, _ = io.WriteString(w, "<html><body>outside text</body></html>")
		}
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	resetPool(t)
	p := NewPipeline(PipelineConfig{AllowedDomains: []string{"listed.test", "frame.test"}})
	defer p.Close()
	res, err := p.scrapeBrowser(context.Background(), "http://listed.test/", 8000, false)
	if err != nil {
		t.Fatalf("a page on the list: %v", err)
	}
	if !strings.Contains(res.Content, "WORKER-RAN") {
		t.Errorf("the page's worker did not run: %q", res.Content)
	}
	mu.Lock()
	defer mu.Unlock()
	var frames int
	for _, line := range seen {
		if strings.HasPrefix(line, "frame.test/") {
			frames++
		}
		if strings.HasPrefix(line, "outside.test/") {
			t.Errorf("a document outside the list was asked for: %s", line)
		}
	}
	if frames != 2 {
		t.Errorf("the frames on the list did not load: %v", seen)
	}
}

// With site isolation, as in a saved-profile browser, a frame on another site
// is a target of its own. The page's interception sees its first document
// only. The documents it loads later, and the frames inside it, get the same
// check through guardChildTargets.
func TestFramesInAnotherProcessAreChecked(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var mu sync.Mutex
	var seen []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		mu.Lock()
		seen = append(seen, r.Host+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		switch r.Host + r.URL.Path {
		case "listed.test/":
			_, _ = io.WriteString(w, `<html><body><iframe src="http://frame.test/moves"></iframe><iframe src="http://frame.test/nests"></iframe></body></html>`)
		case "frame.test/moves":
			_, _ = io.WriteString(w, `<html><body><script>fetch("/rtc-"+typeof RTCPeerConnection);setTimeout(function(){location.href="http://outside.test/moved"},300)</script></body></html>`)
		case "frame.test/nests":
			_, _ = io.WriteString(w, `<html><body><script>setTimeout(function(){var f=document.createElement("iframe");f.src="http://outside.test/nested";document.body.appendChild(f)},300)</script></body></html>`)
		default:
			_, _ = io.WriteString(w, "<html><body>outside text</body></html>")
		}
	}))
	defer upstream.Close()
	l := launcher.New().Bin(chrome.Installed()).HeadlessNew(true).Set("no-sandbox").
		Set("proxy-server", upstream.URL).Set("proxy-bypass-list", "<-loopback>").
		Delete("disable-site-isolation-trials").Set("disable-features", "TranslateUI")
	control, err := l.Launch()
	if err != nil {
		t.Skipf("the browser did not start: %v", err)
	}
	defer l.Cleanup()
	browser := rod.New().ControlURL(control)
	if err := browser.Connect(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.Close() }()
	page, err := browser.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	allow := func(u *url.URL, document bool) bool {
		return u != nil && !(document && u.Hostname() == "outside.test")
	}
	for _, unfiltered := range []bool{false, true} {
		mu.Lock()
		seen = nil
		mu.Unlock()
		// Patterns as on the route: documents only, or every request.
		enable := proto.FetchEnable{Patterns: pausePatterns(unfiltered)}
		if err := enable.Call(page); err != nil {
			t.Fatal(err)
		}
		stopPage := page.EachEvent(func(e *proto.FetchRequestPaused) { go answerPaused(page, e, allow) })
		go stopPage()
		var broken atomic.Bool
		stop, err := guardChildTargets(page, unfiltered, allow, func() { broken.Store(true) })
		if err != nil {
			t.Fatal(err)
		}
		if err := page.Navigate("http://listed.test/"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		stop()
		_ = page.Navigate("about:blank")
		_ = proto.FetchDisable{}.Call(page)

		mu.Lock()
		frames := 0
		// Where every request is checked here, the frame has no WebRTC.
		rtc := map[bool]string{false: "frame.test/rtc-function", true: "frame.test/rtc-undefined"}[unfiltered]
		if !slices.Contains(seen, rtc) {
			t.Errorf("unfiltered=%v: no %s in %v", unfiltered, rtc, seen)
		}
		for _, line := range seen {
			if line == "frame.test/moves" || line == "frame.test/nests" {
				frames++
			}
			if strings.HasPrefix(line, "outside.test/") {
				t.Errorf("unfiltered=%v: a document the check refuses was asked for: %s", unfiltered, line)
			}
		}
		mu.Unlock()
		if frames != 2 || broken.Load() {
			t.Errorf("unfiltered=%v: the frames did not load (broken=%v): %v", unfiltered, broken.Load(), seen)
		}
	}
}

// A worklet is a target of its own that cannot pause requests. It is let go
// like a worker, what it loads is checked with its page, and the page is not
// ended over it.
func TestWorkletsDoNotEndThePage(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/paint.js" {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `registerPaint("dots", class { paint() {} })`)
			return
		}
		_, _ = io.WriteString(w, `<html><body><script>
CSS.paintWorklet.addModule("/paint.js").then(function(){document.title="PAINT-OK"},function(){document.title="PAINT-FAILED"})
</script></body></html>`)
	}))
	defer srv.Close()
	l := launcher.New().Bin(chrome.Installed()).HeadlessNew(true).Set("no-sandbox")
	control, err := l.Launch()
	if err != nil {
		t.Skipf("the browser did not start: %v", err)
	}
	defer l.Cleanup()
	browser := rod.New().ControlURL(control)
	if err := browser.Connect(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.Close() }()
	page, err := browser.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var paused []string
	allow := func(u *url.URL, _ bool) bool {
		mu.Lock()
		paused = append(paused, u.Path)
		mu.Unlock()
		return true
	}
	if err := (proto.FetchEnable{Patterns: pausePatterns(true)}).Call(page); err != nil {
		t.Fatal(err)
	}
	stopPage := page.EachEvent(func(e *proto.FetchRequestPaused) { go answerPaused(page, e, allow) })
	go stopPage()
	var broken atomic.Bool
	stop, err := guardChildTargets(page, true, allow, func() { broken.Store(true) })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	// Worklets need a secure context, which localhost is.
	if err := page.Navigate(strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)); err != nil {
		t.Fatal(err)
	}
	title := ""
	for range 50 {
		res, err := page.Eval(`() => document.title`)
		if err == nil && res.Value.Str() != "" {
			title = res.Value.Str()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if title != "PAINT-OK" || broken.Load() {
		t.Errorf("the worklet did not run: title %q, page ended %v", title, broken.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(paused, "/paint.js") {
		t.Errorf("the worklet's script was not checked: %v", paused)
	}
}
