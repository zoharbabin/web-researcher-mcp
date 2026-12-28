//go:build live

// Live test: real calls to api.fxtwitter.com and x.com. Run with:
//
//	go test -tags=live -run TestScrapeTwitter.*Live ./internal/scraper/...
package scraper

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestScrapeTwitterProfileLive(t *testing.T) {
	p := NewPipeline(PipelineConfig{})
	if !p.browserEnabled() {
		t.Skip("no browser")
	}
	res, err := p.scrapeTwitter(context.Background(), "https://x.com/golang", 2000)
	if err != nil || res == nil || !strings.Contains(res.Content, "golang") {
		t.Fatalf("res %+v, err %v, want the profile", res, err)
	}
	_, err = p.scrapeTwitter(context.Background(), "https://x.com/zz_no_such_user_q9x7", 2000)
	var se *ScrapeError
	if !errors.As(err, &se) || se.Kind != ErrNotFound {
		t.Fatalf("missing account: err = %v, want not_found", err)
	}
	res, err = p.scrapeTwitter(context.Background(), "https://x.com/golang/followers", 2000)
	if !errors.As(err, &se) || se.Kind != ErrBlocked {
		t.Fatalf("sign-in screen: res %+v, err = %v, want blocked", res, err)
	}
}
