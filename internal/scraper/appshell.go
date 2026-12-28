package scraper

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// Some single-page apps answer 404 for their own deep links and then draw the
// page with scripts (static hosting with a catch-all error page does this). A
// person sees the page, so the browser tier reads it. A real "not found" page
// sends its text in the response, or draws a not-found message.

// appShellMaxWords is the most text a response may carry and still count as an
// empty app shell.
const appShellMaxWords = 30

var notFoundCueRe = regexp.MustCompile(`(?i)\b404\b|not found|(doesn.?t|does not) exist|(can.?t|couldn.?t|cannot) (be )?f(i|ou)nd|no longer (exists|available)|page (is )?(missing|unavailable)|nothing (here|found)`)

// isAppShell reports whether an HTML response holds scripts and next to no text.
func isAppShell(html string) bool {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil || doc.Find("script").Length() == 0 {
		return false
	}
	doc.Find("head, script, style, noscript, template").Remove()
	return len(strings.Fields(doc.Text())) < appShellMaxWords
}

// looksNotFound reports whether a drawn page says there is nothing at the
// address. Only its title and opening are read.
func looksNotFound(title, content string) bool {
	if len(content) > 600 {
		content = content[:600]
	}
	return notFoundCueRe.MatchString(title) || notFoundCueRe.MatchString(content)
}
