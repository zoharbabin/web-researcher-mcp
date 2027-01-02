package scraper

import (
	"errors"
	"net/http"
)

// ALLOWED_DOMAINS limits which sites a scrape may read. The starting URL is
// checked by each entry point; this file covers where a page sends the reader
// next. The browser guards apply the same rule to every document they load.

var errDomainNotAllowed = errors.New("domain not in allowed list")

// restricted reports whether an allowlist is set.
func (p *Pipeline) restricted() bool { return len(p.config.AllowedDomains) > 0 }

// holdRedirects keeps a request that starts on an allowed host on allowed
// hosts. A request to a source's own API starts elsewhere and is left alone.
func (p *Pipeline) holdRedirects(client *http.Client) *http.Client {
	if !p.restricted() {
		return client
	}
	next := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if p.isDomainAllowed(via[0].URL.String()) && !p.isDomainAllowed(req.URL.String()) {
			return errDomainNotAllowed
		}
		return next(req, via)
	}
	return client
}

// offListError is the permanent refusal for a page that left the allowlist.
func offListError(url, tier string) *ScrapeError {
	return validationError(url, tier, errDomainNotAllowed, "access blocked: "+errDomainNotAllowed.Error())
}
