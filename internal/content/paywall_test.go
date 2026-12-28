package content

import (
	"strings"
	"testing"
)

func boolPtr(b bool) *bool { return &b }

func TestPaywallSuspected(t *testing.T) {
	t.Parallel()
	thin, full := PaywallPreviewMaxWords-1, PaywallPreviewMaxWords
	tests := []struct {
		name  string
		url   string
		words int
		sig   StructuredSignals
		want  bool
	}{
		{"markup says paywalled, thin", "https://example.com/a", thin, StructuredSignals{AccessibleForFree: boolPtr(false)}, true},
		{"markup says paywalled, full text", "https://example.com/a", full, StructuredSignals{AccessibleForFree: boolPtr(false)}, false},
		{"markup says free, thin, known publisher", "https://www.wsj.com/a", thin, StructuredSignals{AccessibleForFree: boolPtr(true)}, false},
		{"known publisher, thin, no markup", "https://www.wsj.com/articles/x", thin, StructuredSignals{}, true},
		{"known publisher, full text", "https://www.wsj.com/articles/x", full, StructuredSignals{}, false},
		{"known publisher, 155-word preview (live WSJ case)", "https://www.wsj.com/articles/x", 155, StructuredSignals{}, true},
		{"known publisher bare host", "https://nytimes.com/a", thin, StructuredSignals{}, true},
		{"known publisher subdomain", "https://markets.ft.com/a", thin, StructuredSignals{}, true},
		{"every listed publisher", "https://www.bloomberg.com/a", thin, StructuredSignals{}, true},
		{"unknown site, thin, no markup", "https://example.com/a", thin, StructuredSignals{}, false},
		{"free outlet", "https://www.bbc.com/news/a", thin, StructuredSignals{}, false},
		{"look-alike host", "https://notwsj.com/a", thin, StructuredSignals{}, false},
		{"publisher name in path only", "https://example.com/wsj.com", thin, StructuredSignals{}, false},
		{"bad url", "://", thin, StructuredSignals{}, false},
	}
	for _, tt := range tests {
		if got := PaywallSuspected(tt.url, "", tt.words, tt.sig); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestPaywalledPublishersAreRegistrableDomains(t *testing.T) {
	t.Parallel()
	for _, h := range paywalledPublishers {
		if h != strings.ToLower(h) || strings.HasPrefix(h, "www.") || strings.Count(h, ".") != 1 {
			t.Errorf("%q must be a lower-case registrable domain without www", h)
		}
	}
}

// A preview padded by menus is over the word limit but still asks the reader to
// sign in.
func TestPaywallSuspectedBySignInPrompt(t *testing.T) {
	t.Parallel()
	text := "Two paragraphs.\n\nAlready a subscriber? [Sign In](https://www.wsj.com/client/login)"
	for _, tt := range []struct {
		name  string
		url   string
		text  string
		words int
		sig   StructuredSignals
		want  bool
	}{
		{"padded preview", "https://www.wsj.com/a", text, 725, StructuredSignals{}, true},
		{"full article", "https://www.wsj.com/a", "Body.", 725, StructuredSignals{}, false},
		{"long page that mentions it", "https://www.wsj.com/a", text, paywallCueMaxWords, StructuredSignals{}, false},
		{"markup says free", "https://www.wsj.com/a", text, 725, StructuredSignals{AccessibleForFree: boolPtr(true)}, false},
		{"unknown site", "https://example.com/a", text, 725, StructuredSignals{}, false},
	} {
		if got := PaywallSuspected(tt.url, tt.text, tt.words, tt.sig); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}
