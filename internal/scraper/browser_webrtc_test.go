package scraper

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// WebRTC connects to any address a page names, by UDP or TCP, unless it is made
// to use the proxy.
func TestBrowserWebRTCStaysBehindTheProxy(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	udp, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	var packets, connections atomic.Int32
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := udp.ReadFrom(buf); err != nil {
				return
			}
			packets.Add(1)
		}
	}()
	tcp, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			_ = c.Close()
		}
	}()
	udpPort := strconv.Itoa(udp.LocalAddr().(*net.UDPAddr).Port)
	tcpPort := strconv.Itoa(tcp.Addr().(*net.TCPAddr).Port)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<html><body>`+longArticle+`<script>
			var pc = new RTCPeerConnection({iceServers: [{urls: "stun:127.0.0.1:`+udpPort+`"},
				{urls: "turn:127.0.0.1:`+udpPort+`", username: "u", credential: "p"},
				{urls: "turn:127.0.0.1:`+tcpPort+`?transport=tcp", username: "u", credential: "p"}]});
			pc.createDataChannel("x");
			pc.createOffer().then(function(o) { return pc.setLocalDescription(o) });
			</script></body></html>`)
	}))
	defer srv.Close()
	// The page is on a listed host; the servers it names are not.
	listPrivate(t, "localhost")
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()
	pageURL := "http://localhost:" + strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	if _, err := p.scrapeBrowser(context.Background(), pageURL, 5000, false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ScrapeWithProfile(context.Background(), pageURL, 5000, ProfileSpec{Dir: t.TempDir(), Domain: "localhost"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if n := packets.Load(); n != 0 {
		t.Errorf("the page sent %d UDP packets", n)
	}
	if n := connections.Load(); n != 0 {
		t.Errorf("the page opened %d TCP connections past the proxy", n)
	}
}

// A page can ask the browser to load other pages ahead of time. The browser
// makes those requests itself, past every check of the page's own requests, so
// both browsers run with preloading off.
func TestBrowserPreloadsNothing(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		if r.URL.Path != "/" {
			_, _ = io.WriteString(w, "<html><body>another page</body></html>")
			return
		}
		_, _ = io.WriteString(w, `<html><body>`+longArticle+`
<script type="speculationrules">{"prerender":[{"source":"list","urls":["/prerendered"],"eagerness":"immediate"}],
"prefetch":[{"source":"list","urls":["/prefetched"],"eagerness":"immediate"}]}</script>
<link rel="prerender" href="/linked">
<a href="/prerendered">one</a><a href="/prefetched">two</a></body></html>`)
	}))
	defer srv.Close()
	listPrivate(t, "localhost")
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()
	pageURL := "http://localhost:" + strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	if _, err := p.scrapeBrowser(context.Background(), pageURL, 5000, false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ScrapeWithProfile(context.Background(), pageURL, 5000, ProfileSpec{Dir: t.TempDir(), Domain: "localhost"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	mu.Lock()
	defer mu.Unlock()
	for _, path := range seen {
		if path == "/prerendered" || path == "/prefetched" || path == "/linked" {
			t.Errorf("the browser loaded %s ahead of time", path)
		}
	}
}
