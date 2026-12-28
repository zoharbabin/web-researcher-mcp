package scraper

import (
	"regexp"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/zoharbabin/web-researcher-mcp/internal/content"
)

// Some single-page apps answer 404 for their own deep links and then draw the
// page with scripts (static hosting with a catch-all error page does this). A
// person sees the page, so the browser tier reads it. A real "not found" page
// sends its text in the response, or draws a not-found message.

// appShellMaxWords is the most text a response may carry and still count as an
// empty app shell. When the response carries some text, the drawn page must add
// at least this many words, so a short error page that merely has a script is
// not taken for an app.
const appShellMaxWords = 30

var notFoundCueRe = regexp.MustCompile(`(?i)\b404\b|not found|(doesn.?t|does not) exist|(can.?t|couldn.?t|cannot) (be )?f(i|ou)nd|no longer (exists|available)|page (is )?(missing|unavailable)|nothing (here|found)`)

// isAppShell reports whether an HTML response holds scripts and next to no
// text, and how many words it does hold.
func isAppShell(html string) (int, bool) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil || doc.Find("script").Length() == 0 {
		return 0, false
	}
	doc.Find("head, script, style, noscript, template").Remove()
	// Per text node: doc.Text() glues the words of neighbouring tags together.
	words := 0
	doc.Find("*").Contents().Each(func(_ int, s *goquery.Selection) {
		if goquery.NodeName(s) == "#text" {
			words += content.WordCount(s.Text())
		}
	})
	return words, words < appShellMaxWords
}

// appDrewPage reports whether the scripts drew a page: new text, and no "not
// found" message.
func appDrewPage(shellWords int, title, text string) bool {
	if looksNotFound(title, text) {
		return false
	}
	// An empty response: whatever is there now was drawn.
	return shellWords == 0 || content.WordCount(text) >= shellWords+appShellMaxWords
}

// looksNotFound reports whether a drawn page says there is nothing at the
// address. Only its title and opening are read.
func looksNotFound(title, text string) bool {
	if len(text) > 600 {
		text = text[:600]
	}
	return notFoundCueRe.MatchString(title) || notFoundCueRe.MatchString(text)
}
