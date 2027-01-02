package scraper

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zoharbabin/web-researcher-mcp/internal/cookievault"
	"github.com/zoharbabin/web-researcher-mcp/internal/netenv"
)

var longArticle = "<article>" + strings.Repeat("<p>ordinary public text for the reader to extract.</p>", 10) + "</article>"

// The page is on a listed host; the server it reaches out to is not listed. The
// proxy is the only thing that sees a WebSocket.
func TestBrowserWebSocketsAndSubresourcesStayPublic(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var hits atomic.Int32
	victim := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer victim.Close()

	var listedSocket atomic.Bool
	var script string
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			listedSocket.Store(strings.EqualFold(r.Header.Get("Upgrade"), "websocket"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>"+longArticle+script+"</body></html>")
	}))
	defer page.Close()
	pageURL := strings.Replace(page.URL, "127.0.0.1", "localhost", 1)
	script = `<script>new WebSocket("` + strings.Replace(victim.URL, "http", "ws", 1) + `/socket");
		new WebSocket("` + strings.Replace(pageURL, "http", "ws", 1) + `/ok");
		fetch("` + victim.URL + `/fetch",{mode:"no-cors"}).catch(function(){});</script>
		<img src="` + victim.URL + `/img"><iframe src="` + victim.URL + `/frame"></iframe>`

	listPrivate(t, "localhost")
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()
	if res, err := p.scrapeBrowser(context.Background(), pageURL, 5000, false); err != nil || res == nil {
		t.Fatalf("listed page: %v", err)
	}
	time.Sleep(time.Second)
	if n := hits.Load(); n != 0 {
		t.Errorf("the unlisted server got %d requests", n)
	}
	if !listedSocket.Load() {
		t.Error("the WebSocket to the listed host did not get through")
	}

	// The signed-in profile browser sits behind the same proxy.
	listedSocket.Store(false)
	res, err := p.ScrapeWithProfile(context.Background(), pageURL, 5000, ProfileSpec{Dir: t.TempDir(), Domain: "localhost"})
	if err != nil || res == nil {
		t.Fatalf("profile: %v", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("profile: the unlisted server got %d requests", n)
	}
	if !listedSocket.Load() {
		t.Error("profile: the WebSocket to the listed host did not get through")
	}
}

// An upstream proxy that wants a Basic sign-in gets it from the server, which
// the browser could not do by itself. That holds for the cookie context too.
func TestBrowserSignsInThroughTheServer(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cret"))
	var served atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != want {
			w.Header().Set("Proxy-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		served.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>"+longArticle+"</body></html>")
	}))
	defer upstream.Close()
	withUser := strings.Replace(upstream.URL, "http://", "http://alice:s3cret@", 1)
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return withUser
		}
		return ""
	}})
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()

	for name, ctx := range map[string]context.Context{
		"plain":   context.Background(),
		"cookies": WithCookies(context.Background(), []cookievault.Cookie{hostOnly("sid", "probe", "site.test")}),
	} {
		res, err := p.scrapeBrowser(ctx, "http://site.test/", 5000, false)
		if err != nil || res == nil || !strings.Contains(res.Content, "ordinary public text") {
			t.Errorf("%s: %v %+v", name, err, res)
		}
	}
	if served.Load() == 0 {
		t.Error("nothing went through the upstream proxy")
	}
}

func TestEgressProxyNeedsItsPassword(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	e, err := egressFor(egressPolicy{allowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []*url.Userinfo{nil, url.UserPassword(egressUser, "guess")} {
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: e.addr, User: user})}}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("status %d without the password", res.StatusCode)
		}
	}
	if hits.Load() != 0 {
		t.Error("a request got through without the password")
	}
	if e.ownsChallenge("http://evil.example:80") {
		t.Error("the password would be given to another origin")
	}
}

func TestEgressProxyRefusesPrivateTunnels(t *testing.T) {
	var mu sync.Mutex
	accepted := 0
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted++
			mu.Unlock()
			_ = c.Close()
		}
	}()
	e, err := egressFor(egressPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{ln.Addr().String(), "169.254.169.254:80", "metadata.google.internal:443"} {
		conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", e.addr)
		if err != nil {
			t.Fatal(err)
		}
		auth := base64.StdEncoding.EncodeToString([]byte(egressUser + ":" + e.password))
		_, _ = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\nProxy-Authorization: Basic "+auth+"\r\n\r\n")
		buf := make([]byte, 64)
		n, _ := conn.Read(buf)
		_ = conn.Close()
		if !strings.Contains(string(buf[:n]), "403") {
			t.Errorf("CONNECT %s answered %q", target, buf[:n])
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if accepted != 0 {
		t.Errorf("the private listener got %d connections", accepted)
	}
}

// A proxy sign-in the server cannot do is left to the browser, for the site
// that met it and until the network settings change.
func TestUnanswerableProxySignInGoesNative(t *testing.T) {
	var mu sync.Mutex
	offer := "Negotiate"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		w.Header().Set("Proxy-Authenticate", offer)
		mu.Unlock()
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer upstream.Close()
	proxyURL := upstream.URL
	now := time.Now()
	useNetwork(t, netenv.Options{
		Getenv: func(k string) string {
			mu.Lock()
			defer mu.Unlock()
			if k == "HTTP_PROXY" || k == "HTTPS_PROXY" {
				return proxyURL
			}
			return ""
		},
		Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
	})
	e := &egressProxy{password: "x", transport: newSSRFSafeTransport(false, &http.Transport{})}
	ask := func(method string) *httptest.ResponseRecorder {
		signIns = &signInSites{}
		req := httptest.NewRequestWithContext(context.Background(), method, "http://site.test/", nil)
		if method == http.MethodConnect {
			req = httptest.NewRequestWithContext(context.Background(), method, "//site.test:443", nil)
			req.Host = "site.test:443"
		}
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(egressUser+":x")))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	// A proxy that asks for a name and password is not one the browser can
	// sign in to: it has none to give. The site stays on the filtering proxy.
	mu.Lock()
	offer = `Basic realm="corp"`
	mu.Unlock()
	for _, method := range []string{http.MethodConnect, http.MethodGet} {
		rec := ask(method)
		if n := len(signIns.proxy); rec.Code != http.StatusBadGateway || n != 0 {
			t.Errorf("%s, name and password: status %d, %d sites left to the browser", method, rec.Code, n)
		}
	}
	mu.Lock()
	offer = "NTLM"
	mu.Unlock()
	for _, method := range []string{http.MethodConnect, http.MethodGet} {
		rec := ask(method)
		// The sign-in is recorded for the address that met it, and no other.
		addr, other := "http://site.test:80", "https://site.test:443"
		if method == http.MethodConnect {
			addr, other = other, addr
		}
		if got := signIns.proxyFor(addr); rec.Code != http.StatusBadGateway || got != upstream.URL {
			t.Errorf("%s: status %d, browser signs in to %q, want %q", method, rec.Code, got, upstream.URL)
		}
		if got := signIns.proxyFor(other); got != "" {
			t.Errorf("%s: the sign-in for %s also opened %s (%q)", method, addr, other, got)
		}
		// Nor the other kind of page on the same port.
		twin := strings.NewReplacer("http://", "https://", "https://", "http://").Replace(addr)
		if got := signIns.proxyFor(twin); got != "" {
			t.Errorf("%s: the sign-in for %s also opened %s (%q)", method, addr, twin, got)
		}
		if got := signIns.proxyFor("http://other.test:80"); got != "" {
			t.Errorf("%s: a site that met no sign-in is treated as one that did (%q)", method, got)
		}
	}
	mu.Lock()
	proxyURL, now = "", now.Add(time.Minute)
	mu.Unlock()
	netenv.Default().RootCAs() // any read notices the change
	if got := signIns.proxyFor("http://site.test:80"); got != "" {
		t.Errorf("still signing in to %q after the settings changed", got)
	}
}

// The browser that signs in by itself talks to that proxy and to nothing else,
// and only for the site that needs it.
func TestBrowserSignInKeepsEverythingOnTheProxy(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var direct atomic.Int32
	victim := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { direct.Add(1) }))
	defer victim.Close()
	page := "<html><body>" + longArticle + `<script>new WebSocket("ws://socket.test/live");</script><img src="` + victim.URL + `/img"></body></html>`
	// A WebSocket is not paused for a check like other requests, so on this
	// route none is opened, to a private address or to any other.
	inward := "<html><body>" + longArticle + `<script>new WebSocket("` + strings.Replace(victim.URL, "http", "ws", 1) + `/socket");</script></body></html>`

	// The proxy wants a sign-in for one site. It lets the second plain request
	// in, as it would a browser that signed in, and never opens a tunnel.
	var refused atomic.Int32
	var mu sync.Mutex
	var tunnels []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodConnect:
			mu.Lock()
			tunnels = append(tunnels, r.Host)
			mu.Unlock()
		case !strings.HasPrefix(r.Host, "signin.test") || refused.Add(1) > 1:
			w.Header().Set("Content-Type", "text/html")
			if r.URL.Path == "/inward" {
				_, _ = io.WriteString(w, inward)
				return
			}
			_, _ = io.WriteString(w, page)
			return
		}
		w.Header().Set("Proxy-Authenticate", "Negotiate")
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	// socketTunnels are the tunnels the proxy was asked for on behalf of the
	// pages' WebSockets.
	socketTunnels := func() (out []string) {
		mu.Lock()
		defer mu.Unlock()
		for _, host := range tunnels {
			if strings.HasPrefix(host, "socket.test") || host == strings.TrimPrefix(victim.URL, "http://") {
				out = append(out, host)
			}
		}
		return out
	}
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" || k == "HTTPS_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()

	res, err := p.scrapeBrowser(context.Background(), "http://signin.test/", 5000, false)
	if err != nil || res == nil || !strings.Contains(res.Content, "ordinary public text") {
		t.Fatalf("the site behind the sign-in: %v", err)
	}
	time.Sleep(time.Second)
	if n := direct.Load(); n != 0 {
		t.Errorf("the page reached a private server %d times", n)
	}
	if got := socketTunnels(); len(got) != 0 {
		t.Errorf("the proxy was asked to open WebSockets: %v", got)
	}

	res, err = p.scrapeBrowser(context.Background(), "http://signin.test/inward", 5000, false)
	if err != nil || res == nil || !strings.Contains(res.Content, "ordinary public text") {
		t.Errorf("a page that tries a WebSocket to a private address: %v", err)
	}
	time.Sleep(time.Second)
	if n := direct.Load(); n != 0 {
		t.Errorf("the WebSocket reached a private server %d times", n)
	}
	if got := socketTunnels(); len(got) != 0 {
		t.Errorf("the proxy was asked to open WebSockets: %v", got)
	}

	// Another site is not affected: it still goes through the filtering proxy.
	if got := signIns.proxyFor("http://other.test:80"); got != "" {
		t.Fatalf("other.test is treated as a sign-in site (%q)", got)
	}
	if res, err := p.scrapeBrowser(context.Background(), "http://other.test/", 5000, false); err != nil || res == nil {
		t.Fatalf("another site: %v", err)
	}
	time.Sleep(time.Second)
	if n := direct.Load(); n != 0 {
		t.Errorf("a page on another site reached a private server %d times", n)
	}
}

// On the sign-in route the browser has one proxy. A request that the machine's
// settings send another way (NO_PROXY here) is not handed to that proxy, and a
// sign-in asked for one scheme and port does not open the route for another.
func TestSignInRouteFollowsTheProxyRules(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	testDNS(t, func(string) (net.IP, time.Duration) { return net.ParseIP("93.184.216.34"), 0 })
	var refused atomic.Int32
	var mu sync.Mutex
	var hosts []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		if r.Method == http.MethodConnect || (strings.HasPrefix(r.Host, "signin.test") && refused.Add(1) == 1) {
			w.Header().Set("Proxy-Authenticate", "Negotiate")
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>"+longArticle+`<img src="http://bypass.test/img"><img src="http://through.test/img">
<script>fetch("http://bypass.test/data").catch(function(){})</script></body></html>`)
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		switch k {
		case "HTTP_PROXY", "HTTPS_PROXY":
			return upstream.URL
		case "NO_PROXY":
			return "bypass.test"
		}
		return ""
	}})
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()

	res, err := p.scrapeBrowser(context.Background(), "http://signin.test/", 5000, false)
	if err != nil || res == nil || !strings.Contains(res.Content, "ordinary public text") {
		t.Fatalf("the site behind the sign-in: %v", err)
	}
	time.Sleep(time.Second)
	mu.Lock()
	var through bool
	for _, host := range hosts {
		if strings.HasPrefix(host, "bypass.test") {
			t.Errorf("a NO_PROXY host was sent to the proxy: %s", host)
		}
		through = through || strings.HasPrefix(host, "through.test")
	}
	mu.Unlock()
	if !through {
		t.Error("a host the settings send to the proxy did not load")
	}

	if got := signInProxy("http://signin.test/"); got == "" {
		t.Error("the sign-in was not recorded for the page's own address")
	}
	for _, other := range []string{"https://signin.test/", "http://signin.test:8080/"} {
		if got := signInProxy(other); got != "" {
			t.Errorf("%s uses the sign-in route (%s) that was opened for http://signin.test/", other, got)
		}
	}

	// A browser moves an http address of an https-only site to port 443 by
	// itself, so that is where the sign-in was asked for.
	signIns.add("https://secure.test:443", &netenv.ProxyError{Proxy: strings.TrimPrefix(upstream.URL, "http://"), Status: http.StatusProxyAuthRequired, Offers: []string{"negotiate"}})
	if got := signInProxy("http://secure.test/"); got != upstream.URL {
		t.Errorf("http://secure.test/ got %q, want the sign-in route opened for its port 443", got)
	}
	if got := signInProxy("http://secure.test:8080/"); got != "" {
		t.Errorf("http://secure.test:8080/ uses the sign-in route (%s) opened for port 443", got)
	}
}

// A sign-in asked for a site's port 443 is judged by the https route, and the
// page is opened at its https address: with a proxy for https only, the plain
// address has another route and is never sent to that proxy.
func TestSignInAfterAnUpgradeUsesTheHTTPSRoute(t *testing.T) {
	const proxy = "http://127.0.0.1:9"
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTPS_PROXY" {
			return proxy
		}
		return ""
	}})
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	signIns.add("https://secure.test:443", &netenv.ProxyError{Proxy: "127.0.0.1:9", Status: http.StatusProxyAuthRequired, Offers: []string{"negotiate"}})

	for asked, want := range map[string]struct{ proxy, open string }{
		"http://secure.test/docs?q=1":  {proxy, "https://secure.test/docs?q=1"},
		"https://secure.test/docs":     {proxy, "https://secure.test/docs"},
		"http://secure.test:8080/docs": {"", "http://secure.test:8080/docs"},
		"http://other.test/docs":       {"", "http://other.test/docs"},
	} {
		gotProxy, gotOpen := signInRoute(asked)
		if gotProxy != want.proxy || gotOpen != want.open {
			t.Errorf("%s: proxy %q, opens %q; want %q, %q", asked, gotProxy, gotOpen, want.proxy, want.open)
		}
		if _, upstream, open, err := browserEgress(false, asked); want.proxy != "" && (err != nil || upstream != want.proxy || open != want.open) {
			t.Errorf("%s: the browser's route is %q, opening %q (%v)", asked, upstream, open, err)
		}
	}

	// A saved sign-in's page is checked as it will be opened too. Here only
	// the proxy can resolve the name, so a check of the plain address fails.
	testDNS(t, func(string) (net.IP, time.Duration) { return net.ParseIP("93.184.216.34"), 10 * time.Second })
	p := NewPipeline(PipelineConfig{ChromePath: chromeDisabled})
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_, err := p.scrapeWithProfileOnce(ctx, "http://secure.test/docs", 5000, ProfileSpec{Domain: "secure.test"})
	if err == nil || !strings.Contains(err.Error(), "browser tier disabled") {
		t.Errorf("the saved sign-in's page was stopped before the browser: %v", err)
	}
}

// Over HTTP the callers are different people: the cookies one scrape is given
// must not ride on the next.
func TestIsolatedBrowserScrapesShareNoCookies(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var second atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "first-caller"})
		case "/me":
			second.Store(r.Header.Get("Cookie"))
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>"+longArticle+"</body></html>")
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	for _, isolate := range []bool{false, true} {
		second.Store("")
		resetPool(t)
		p := NewPipeline(PipelineConfig{IsolateBrowserScrapes: isolate})
		for _, path := range []string{"/login", "/me"} {
			if _, err := p.scrapeBrowser(context.Background(), "http://site.test"+path, 5000, false); err != nil {
				t.Fatalf("isolate=%v %s: %v", isolate, path, err)
			}
		}
		p.Close()
		got := second.Load().(string)
		if isolate && got != "" {
			t.Errorf("the second scrape sent the first one's cookie: %q", got)
		}
		if !isolate && got == "" {
			t.Error("control: the shared context kept no cookie, so this test proves nothing")
		}
	}
}

// A public page may not reach a listed internal site, by any door.
func TestPublicPagesCannotReachListedHosts(t *testing.T) {
	var internal atomic.Int32
	var wikiMu sync.Mutex
	var wikiPaths []string
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Logf("listed site got %s %s upgrade=%q", r.Method, r.URL.Path, r.Header.Get("Upgrade"))
		internal.Add(1)
		wikiMu.Lock()
		wikiPaths = append(wikiPaths, r.URL.Path)
		wikiMu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/out-and-back": // to a public site, which sends the request back in
			http.Redirect(w, r, "http://site.test/redirect", http.StatusFound)
		case "/out-to-a-frame": // to a public page that frames this site
			http.Redirect(w, r, "http://site.test/shell", http.StatusFound)
		case "/embeds": // a public page in a frame
			_, _ = io.WriteString(w, "<html><body>"+longArticle+`<iframe src="http://site.test/script"></iframe></body></html>`)
		default:
			_, _ = io.WriteString(w, "<html><body>"+strings.Repeat("<p>internal wiki secret text here</p>", 10)+"</body></html>")
		}
	}))
	defer wiki.Close()
	wikiURL := strings.Replace(wiki.URL, "127.0.0.1", "localhost", 1)

	// The public site, which only the proxy can reach.
	pages := map[string]string{
		"/script": longArticle + `<script>new WebSocket("` + strings.Replace(wikiURL, "http", "ws", 1) + `/s");
			fetch("` + wikiURL + `/f",{mode:"no-cors"}).catch(function(){});</script><img src="` + wikiURL + `/i">`,
		"/frame": `<iframe src="` + wikiURL + `/frame"></iframe>`,
		"/leave": longArticle + `<script>location.href = "` + wikiURL + `/js"</script>`,
		// A listed name that only the proxy can resolve.
		"/script-far": longArticle + `<script>fetch("http://wiki.corp.invalid/f",{method:"POST",mode:"no-cors"}).catch(function(){});</script><iframe src="http://wiki.corp.invalid/i"></iframe>`,
		"/leave-far":  longArticle + `<script>location.href = "http://wiki.corp.invalid/js"</script>`,
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Host == "wiki.corp.invalid":
			internal.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html><body>"+strings.Repeat("<p>internal wiki secret text here</p>", 10)+"</body></html>")
			return
		case r.URL.Path == "/redirect":
			http.Redirect(w, r, wikiURL+"/r", http.StatusFound)
			return
		case r.URL.Path == "/shell": // a thin page whose frame the pipeline would follow
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, iframeShellHTML("Wrapper", "Above-the-fold blurb.", wikiURL+"/framed"))
			return
		case r.URL.Path == "/redirect-far":
			http.Redirect(w, r, "http://wiki.corp.invalid/r", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>"+pages[r.URL.Path]+"</body></html>")
	}))
	defer proxy.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" {
			return proxy.URL
		}
		return ""
	}})
	listPrivate(t, "localhost", "wiki.corp.invalid")
	resetPool(t)
	config := PipelineConfig{}
	if !chromeAvailable() {
		config.ChromePath = chromeDisabled
	}
	p := NewPipeline(config)
	defer p.Close()

	for _, path := range []string{"/redirect", "/script", "/frame", "/shell", "/leave", "/redirect-far", "/script-far", "/leave-far"} {
		for _, raw := range []bool{false, true} {
			var res *ScrapeResult
			if raw {
				res, _ = p.ScrapeRaw(context.Background(), "http://site.test"+path, 5000)
			} else {
				res, _ = p.Scrape(context.Background(), "http://site.test"+path, 5000)
			}
			if res != nil && strings.Contains(res.Content, "internal wiki secret") {
				t.Errorf("%s raw=%v: a public page delivered internal content", path, raw)
			}
		}
		_ = p.ExtractLinks(context.Background(), "http://site.test"+path)
	}
	// A link found elsewhere does not open a listed page, in any way of reading it.
	found := FoundElsewhere(context.Background())
	if res, err := p.Scrape(found, wikiURL+"/home", 5000); res != nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Errorf("a found link to the listed site: result %v, err %v", res, err)
	}
	if links := p.ExtractLinks(found, wikiURL+"/home"); links != nil {
		t.Errorf("links from a found link to the listed site: %v", links)
	}
	time.Sleep(time.Second)
	if n := internal.Load(); n != 0 {
		t.Errorf("the listed site got %d requests from public pages", n)
	}
	// Started on the listed host itself, it opens.
	res, err := p.Scrape(context.Background(), wikiURL+"/home", 5000)
	if err != nil || !strings.Contains(res.Content, "internal wiki secret") {
		t.Fatalf("the listed site itself: %v", err)
	}

	// A listed page does not lend its reach to a public one it brings in: not
	// to a site it redirects to, and not to a page it shows in a frame.
	for _, raw := range []bool{false, true} {
		if raw {
			res, _ = p.ScrapeRaw(context.Background(), wikiURL+"/out-and-back", 5000)
		} else {
			res, _ = p.Scrape(context.Background(), wikiURL+"/out-and-back", 5000)
		}
		if res != nil && strings.Contains(res.Content, "internal wiki secret") {
			t.Errorf("raw=%v: a public site sent the request back to the listed one", raw)
		}
	}
	// Nor to a public page it redirects to that frames the listed site: the
	// frame belongs to the page that named it, not to the address asked for.
	_, _ = p.Scrape(context.Background(), wikiURL+"/out-to-a-frame", 5000)
	_, _ = p.ScrapeRaw(context.Background(), wikiURL+"/out-to-a-frame", 5000)
	if chromeAvailable() {
		if _, err := p.scrapeBrowser(context.Background(), wikiURL+"/embeds", 5000, false); err != nil {
			t.Errorf("a listed page with a public frame: %v", err)
		}
		_, _ = p.scrapeBrowser(context.Background(), wikiURL+"/out-and-back", 5000, false)
	}
	time.Sleep(time.Second)
	wikiMu.Lock()
	defer wikiMu.Unlock()
	for _, path := range wikiPaths {
		switch path {
		case "/r", "/f", "/i", "/s", "/framed":
			t.Errorf("a public page reached the listed site at %s", path)
		}
	}
}

// A website's own 407 must not switch the filtering proxy off.
func TestWebsite407DoesNotGoNative(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer site.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect { // the proxy itself asks for nothing
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Proxy-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer upstream.Close()
	for name, setup := range map[string]struct{ proxy, target string }{
		"direct":          {"", site.URL},
		"through a proxy": {upstream.URL, "http://site.test/x"},
	} {
		useNetwork(t, netenv.Options{Getenv: func(k string) string {
			if k == "HTTP_PROXY" {
				return setup.proxy
			}
			return ""
		}})
		signIns = &signInSites{}
		e := &egressProxy{password: "x", policy: egressPolicy{allowPrivate: true}, transport: newSSRFSafeTransport(true, &http.Transport{})}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, setup.target, nil)
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(egressUser+":x")))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if n := signInCount(); rec.Code != http.StatusBadGateway || n != 0 {
			t.Errorf("%s: status %d, treated as a proxy sign-in (%d recorded)", name, rec.Code, n)
		}
	}
}

// The browser must not guess a character set for a page that names its own.
func TestEgressProxyAddsNoContentType(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		_, _ = w.Write([]byte(`<html><head><meta charset="iso-8859-1"></head><body>caf\xe9</body></html>`))
	}))
	defer site.Close()
	e, err := egressFor(egressPolicy{allowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: e.addr, User: url.UserPassword(egressUser, e.password)})}}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, site.URL, nil)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got := res.Header.Get("Content-Type"); got != "" {
		t.Errorf("the proxy added Content-Type %q", got)
	}
}

func TestLinksIntoListedHostsAreNotFollowed(t *testing.T) {
	listPrivate(t, "*.corp.example")
	for _, c := range []struct {
		from, found string
		want        bool
	}{
		{"https://brand.example.com/", "https://wiki.corp.example/colors", true},
		{"https://wiki.corp.example/", "https://git.corp.example/colors", false},
		{"https://brand.example.com/", "https://example.com/colors", false},
	} {
		if got := LeadsToListedHost(c.from, c.found); got != c.want {
			t.Errorf("%s -> %s = %v", c.from, c.found, got)
		}
	}
}

// A page that never met a proxy sign-in cannot get the sign-in route by
// redirecting to a site that did: its second load would skip the filter.
func TestRedirectToSignInSiteKeepsTheFilter(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	var mu sync.Mutex
	var seen []string
	var loads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "signin.test") {
			w.Header().Set("Proxy-Authenticate", "Negotiate")
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.Host)
		mu.Unlock()
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path != "/" {
			return
		}
		if loads.Add(1) == 1 {
			http.Redirect(w, r, "http://signin.test/", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "<html><body>"+longArticle+`<script>
new WebSocket("ws://10.1.2.3:8080/internal");
new WebSocket("ws://wiki.corp.invalid/listed");
new WebSocket("ws://169.254.169.254/meta");</script></body></html>`)
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" || k == "HTTPS_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	listPrivate(t, "wiki.corp.invalid")
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	resetPool(t)
	p := NewPipeline(PipelineConfig{IsolateBrowserScrapes: true})
	defer p.Close()

	_, _ = p.scrapeBrowser(context.Background(), "http://hostile.test/", 5000, false)
	time.Sleep(time.Second)
	if loads.Load() != 1 {
		t.Errorf("the page was loaded %d times, want once", loads.Load())
	}
	if got := signIns.proxyFor("http://hostile.test:80"); got != "" {
		t.Errorf("hostile.test was recorded as a sign-in site (%q)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, line := range seen {
		if strings.Contains(line, "10.1.2.3") || strings.Contains(line, "wiki.corp") || strings.Contains(line, "169.254") {
			t.Errorf("went past the filtering proxy: %s", line)
		}
	}
}

// A website reached directly that answers 407 by itself is not a proxy asking
// for a sign-in, also when only HTTPS requests have a proxy and that one does.
func TestWebsite407OnADirectRouteIsNotASignIn(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer site.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Proxy-Authenticate", "Negotiate")
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTPS_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	testDNS(t, func(string) (net.IP, time.Duration) { return net.IPv4(127, 0, 0, 1), 0 })
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	e := &egressProxy{password: "x", policy: egressPolicy{allowPrivate: true}, transport: newSSRFSafeTransport(true, &http.Transport{})}
	target := strings.Replace(site.URL, "127.0.0.1", "site.test", 1) + "/"
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(egressUser+":x")))
	e.ServeHTTP(httptest.NewRecorder(), req)
	if n := signInCount(); n != 0 {
		t.Errorf("the site was recorded as a sign-in site (%d recorded)", n)
	}
}

// signInCount is how many addresses have a sign-in recorded.
func signInCount() int {
	signIns.mu.Lock()
	defer signIns.mu.Unlock()
	return len(signIns.proxy)
}

// Where the browser signs in to the proxy by itself, workers and frames in
// another process are outside the page's own interception. They keep working,
// and their requests get the same check.
func TestSignInRouteGuardsWorkersAndFrames(t *testing.T) {
	if !chromeAvailable() {
		t.Skip("no browser installed")
	}
	show := `<script>function show(x){var p=document.createElement("p");p.textContent=x;document.querySelector("article").appendChild(p)}
addEventListener("message",function(e){show(e.data)})</script>`
	worker := func(target string) string {
		return `<script>var w=new Worker(URL.createObjectURL(new Blob(['fetch("` + target + `").then(function(r){return r.text()}).then(function(t){postMessage("WORKER-"+t)},function(){postMessage("WORKER-REFUSED")})'])));w.onmessage=function(e){show(e.data)}</script>`
	}
	frame := func(target string) string {
		return `<script>fetch("` + target + `").then(function(r){return r.text()}).then(function(t){parent.postMessage("FRAME-"+t,"*")},function(){parent.postMessage("FRAME-REFUSED","*")})</script>`
	}
	var mu sync.Mutex
	var seen []string
	var refused atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect && !strings.HasPrefix(r.Host, "signin.test") {
			mu.Lock()
			seen = append(seen, r.Host)
			mu.Unlock()
		}
		if r.Method == http.MethodConnect || (strings.HasPrefix(r.Host, "signin.test") && refused.Add(1) == 1) {
			w.Header().Set("Proxy-Authenticate", "Negotiate")
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		mu.Lock()
		seen = append(seen, r.Host+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/html")
		switch r.Host + r.URL.Path {
		case "signin.test/ok":
			_, _ = io.WriteString(w, "<html><body>"+longArticle+show+worker("http://signin.test/data")+`<iframe src="http://frame.test/ok"></iframe></body></html>`)
		case "signin.test/inward":
			_, _ = io.WriteString(w, "<html><body>"+longArticle+show+worker("http://10.1.2.3/secret")+
				`<script>var n=new Worker("/worker.js");n.onmessage=function(e){show(e.data)}</script>`+
				// WebRTC over TCP and preloads are not paused for a check either.
				`<script>function turn(w,ip){try{var pc=new w.RTCPeerConnection({iceServers:[{urls:"turn:"+ip+":8080?transport=tcp",username:"u",credential:"p"}]});
pc.createDataChannel("x");pc.createOffer().then(function(o){return pc.setLocalDescription(o)});show("RTC-STARTED")}catch(e){show("RTC-REFUSED")}}
turn(window,"10.2.2.2");var blank=document.createElement("iframe");document.body.appendChild(blank);turn(blank.contentWindow,"10.2.2.3")</script>`+
				`<link rel="prefetch" href="http://10.3.3.1/ahead"><link rel="prerender" href="http://10.3.3.2/ahead"><link rel="prerender" href="https://10.3.3.4/ahead">`+
				`<script type="speculationrules">{"prefetch":[{"source":"list","urls":["http://10.3.3.3/ahead"],"eagerness":"immediate"}],"prerender":[{"source":"list","urls":["/ahead"],"eagerness":"immediate"}]}</script>`+
				`<iframe src="http://frame.test/inward"></iframe></body></html>`)
		case "signin.test/worker.js":
			// A worker loaded by URL, its WebSocket, and a worker inside it.
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, `new WebSocket("ws://10.6.6.6:8080/live");
fetch("http://10.4.4.4/secret").then(function(){postMessage("LOADED-OK")},function(){postMessage("LOADED-REFUSED")});
var inner=new Worker(URL.createObjectURL(new Blob(['new WebSocket("wss://10.7.7.7/live");fetch("http://10.5.5.5/secret").then(function(){postMessage("INNER-OK")},function(){postMessage("INNER-REFUSED")})'])));
inner.onmessage=function(e){postMessage(e.data)}`)
		case "signin.test/socket":
			_, _ = io.WriteString(w, "<html><body>"+longArticle+`<script>new Worker(URL.createObjectURL(new Blob(['new WebSocket("ws://10.1.2.3:8080/live")'])))</script></body></html>`)
		case "frame.test/ok":
			_, _ = io.WriteString(w, "<html><body>"+frame("http://frame.test/data")+"</body></html>")
		case "frame.test/inward":
			_, _ = io.WriteString(w, "<html><body>"+frame("http://10.9.9.9/secret")+"</body></html>")
		default:
			_, _ = io.WriteString(w, "OK")
		}
	}))
	defer upstream.Close()
	useNetwork(t, netenv.Options{Getenv: func(k string) string {
		if k == "HTTP_PROXY" || k == "HTTPS_PROXY" {
			return upstream.URL
		}
		return ""
	}})
	signIns = &signInSites{}
	t.Cleanup(func() { signIns = &signInSites{} })
	resetPool(t)
	p := NewPipeline(PipelineConfig{})
	defer p.Close()

	res, err := p.scrapeBrowser(context.Background(), "http://signin.test/ok", 8000, false)
	if err != nil {
		t.Fatalf("a page with a worker and a frame: %v", err)
	}
	if !strings.Contains(res.Content, "WORKER-OK") || !strings.Contains(res.Content, "FRAME-OK") {
		t.Errorf("the worker or the frame did not run: %q", res.Content)
	}

	res, err = p.scrapeBrowser(context.Background(), "http://signin.test/inward", 8000, false)
	if err != nil {
		t.Fatalf("a page whose worker and frame ask for private addresses: %v", err)
	}
	for _, want := range []string{"WORKER-REFUSED", "FRAME-REFUSED", "LOADED-REFUSED", "INNER-REFUSED", "RTC-REFUSED"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("no %s in %q", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "RTC-STARTED") {
		t.Errorf("the page opened a WebRTC connection: %q", res.Content)
	}

	// A WebSocket is not paused for a check, so none is opened on this route:
	// the page is read and the proxy hears nothing of the socket.
	if _, err := p.scrapeBrowser(context.Background(), "http://signin.test/socket", 8000, false); err != nil {
		t.Errorf("a page whose worker tries a WebSocket: %v", err)
	}
	time.Sleep(time.Second)
	mu.Lock()
	defer mu.Unlock()
	for _, line := range seen {
		if strings.HasPrefix(line, "10.") || strings.HasSuffix(line, "/ahead") {
			t.Errorf("the proxy was asked for %s", line)
		}
	}
}
