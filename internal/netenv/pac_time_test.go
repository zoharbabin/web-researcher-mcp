package netenv

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// pacSays runs one PAC expression with the script's clock at now.
func pacSays(t *testing.T, expr string, now time.Time) bool {
	t.Helper()
	p, err := compilePAC(`function FindProxyForURL(u, h) { return (` + expr + `) ? "PROXY yes:1" : "DIRECT"; }`)
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	p.now = func() time.Time { return now }
	out := p.proxiesFor(&url.URL{Scheme: "https", Host: "site.test"})
	return len(out) > 0 && out[0] != nil
}

func TestPACDateAndTimeRanges(t *testing.T) {
	t.Parallel()
	// A Wednesday.
	local := time.Date(2026, time.March, 11, 14, 30, 45, 0, time.Local)
	utc := time.Date(2026, time.March, 11, 14, 30, 45, 0, time.UTC)
	for _, c := range []struct {
		expr string
		now  time.Time
		want bool
	}{
		{`weekdayRange("WED")`, local, true},
		{`weekdayRange("THU")`, local, false},
		{`weekdayRange("MON", "FRI")`, local, true},
		{`weekdayRange("THU", "SAT")`, local, false},
		{`weekdayRange("FRI", "MON")`, local, false}, // wraps over the weekend
		{`weekdayRange("SAT", "WED")`, local, true},
		{`weekdayRange("WED", "GMT")`, utc, true},
		{`weekdayRange("MON", "TUE", "GMT")`, utc, false},
		{`weekdayRange("NOPE")`, local, false},

		{`dateRange(11)`, local, true},
		{`dateRange(12)`, local, false},
		{`dateRange("MAR")`, local, true},
		{`dateRange("APR")`, local, false},
		{`dateRange(2026)`, local, true},
		{`dateRange(2025)`, local, false},
		{`dateRange(1, 15)`, local, true},
		{`dateRange(12, 20)`, local, false},
		{`dateRange(25, 5)`, local, false}, // wraps over the month's end
		{`dateRange(25, 11)`, local, true},
		{`dateRange("JAN", "MAR")`, local, true},
		{`dateRange("APR", "DEC")`, local, false},
		{`dateRange("NOV", "FEB")`, local, false},
		{`dateRange(2025, 2027)`, local, true},
		{`dateRange(2027, 2030)`, local, false},
		{`dateRange(1, "MAR", 15, "MAR")`, local, true},
		{`dateRange(12, "MAR", 1, "JUN")`, local, false},
		{`dateRange(20, "DEC", 15, "MAR")`, local, true},
		{`dateRange("JAN", 2026, "JUN", 2026)`, local, true},
		{`dateRange("APR", 2026, "JUN", 2026)`, local, false},
		{`dateRange(1, "JAN", 2026, 11, "MAR", 2026)`, local, true},
		{`dateRange(1, "JAN", 2026, 10, "MAR", 2026)`, local, false},
		{`dateRange(11, "GMT")`, utc, true},
		{`dateRange(1, "JUN", 2026, 1, "AUG", 2026, "GMT")`, utc, false},
		{`dateRange(1, "MAR")`, local, false}, // the two ends name different parts
		{`dateRange()`, local, false},

		{`timeRange(14)`, local, true},
		{`timeRange(15)`, local, false},
		{`timeRange(9, 17)`, local, true},
		{`timeRange(9, 14)`, local, true}, // the end hour counts
		{`timeRange(15, 17)`, local, false},
		{`timeRange(22, 6)`, local, false},
		{`timeRange(22, 15)`, local, false}, // as in browsers, two hours do not wrap
		{`timeRange(14, 0, 14, 30)`, local, true},
		{`timeRange(14, 31, 15, 0)`, local, false},
		{`timeRange(14, 30, 0, 14, 30, 45)`, local, true},
		{`timeRange(14, 30, 46, 14, 31, 0)`, local, false},
		{`timeRange(14, "GMT")`, utc, true},
		{`timeRange(0, 13, "GMT")`, utc, false},
		{`timeRange("x")`, local, false},
	} {
		if got := pacSays(t, c.expr, c.now); got != c.want {
			t.Errorf("%s = %v, want %v", c.expr, got, c.want)
		}
	}
}

// A script that routes plain HTTP by path sees the path. For https it sees the
// origin only, as in browsers.
func TestPACSeesThePathOfPlainHTTPOnly(t *testing.T) {
	t.Parallel()
	p, err := compilePAC(`function FindProxyForURL(u, h) {
		return u.indexOf("/reports/") > 0 ? "PROXY reports:1" : "PROXY other:1" }`)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return p.proxiesFor(u)[0].Host
	}
	if got := ask("http://site.test/reports/q3?x=1"); got != "reports:1" {
		t.Errorf("http with the path: %s, want reports:1", got)
	}
	// Same host, another path: its own answer, not the first one's.
	if got := ask("http://site.test/home"); got != "other:1" {
		t.Errorf("http with another path: %s, want other:1", got)
	}
	if got := ask("https://site.test/reports/q3"); got != "other:1" {
		t.Errorf("https must not show its path to the script: got %s", got)
	}
}

// The script is run for every plain-HTTP URL. A name it looks up is resolved
// once for all of them, and a long URL does not grow the cache.
func TestPACKeepsLookupsAndLongURLsSmall(t *testing.T) {
	t.Parallel()
	p, err := compilePAC(`function FindProxyForURL(u, h) { return isInNet(h, "10.0.0.0", "255.0.0.0") ? "DIRECT" : "PROXY out:1" }`)
	if err != nil {
		t.Fatal(err)
	}
	lookups := 0
	p.lookup = func(string) string { lookups++; return "10.1.2.3" }
	for _, path := range []string{"/a", "/b", "/" + strings.Repeat("x", 5000)} {
		if out := p.proxiesFor(&url.URL{Scheme: "http", Host: "site.test", Path: path}); len(out) != 1 || out[0] != nil {
			t.Fatalf("%.10s: routes = %v, want DIRECT", path, out)
		}
	}
	if lookups != 1 {
		t.Errorf("the name was looked up %d times, want once", lookups)
	}
	if len(p.cache) != 3 {
		t.Errorf("%d answers kept, want one per URL", len(p.cache))
	}
	for key := range p.cache {
		if len(key) > 100 {
			t.Errorf("a key of %d bytes was kept", len(key))
		}
	}
}
