package content

import "strings"

// paywalledPublishers are news hosts that put most articles behind a
// subscription. Free outlets (BBC, Reuters, AP, the Guardian) are not listed.
var paywalledPublishers = []string{
	"wsj.com", "ft.com", "nytimes.com", "washingtonpost.com", "bloomberg.com", "economist.com",
}

// PaywallPreviewMaxWords is the longest page still treated as a possible
// preview. It is above SparseWordThreshold on purpose: a live WSJ preview
// measured 155 words, because headline, deck and byline repeat. Full articles
// run far longer.
const PaywallPreviewMaxWords = 400

// paywallCue is the prompt publishers put under a free preview. A page read
// with a subscription does not carry it. paywallCueMaxWords keeps a long page
// that only mentions it from being flagged.
const (
	paywallCue         = "already a subscriber?"
	paywallCueMaxWords = 1500
)

// PaywallSuspected reports whether a thin page is probably the free preview of
// a paywalled article, not the article. words is the word count of the page as
// delivered.
//
// What the publisher declares decides first: schema.org isAccessibleForFree
// (sig.AccessibleForFree) says false for a paywalled page and true for a free
// one. Without that markup, which some extraction tiers strip, a thin page from
// a known paywalled publisher counts. A page of PaywallPreviewMaxWords words or
// more is a preview only when it carries paywallCue. It is a heuristic: a
// prompt to check, not proof.
func PaywallSuspected(rawURL, text string, words int, sig StructuredSignals) bool {
	free := sig.AccessibleForFree != nil && *sig.AccessibleForFree
	// Menus and related links can push a preview past the word limit, so the
	// sign-in prompt under it counts too.
	if !free && words < paywallCueMaxWords && isPaywalledPublisher(rawURL) && strings.Contains(strings.ToLower(text), paywallCue) {
		return true
	}
	if words >= PaywallPreviewMaxWords {
		return false
	}
	if sig.AccessibleForFree != nil {
		return !free
	}
	return isPaywalledPublisher(rawURL)
}

func isPaywalledPublisher(rawURL string) bool {
	host := classifyHost(rawURL)
	for _, h := range paywalledPublishers {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
