package search

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// vaswaniTitleBlock is the first Exa highlight seen live for the Attention
// paper's PDF: a title block, no abstract.
const vaswaniTitleBlock = "## Attention Is All You Need\n\nAshish Vaswani∗ Google Brain avaswani@google.com\n\nNoam Shazeer∗ Google Brain noam@google.com\n\nNiki Parmar∗ Google Research nikip@google.com\n\nJakob Uszkoreit∗ Google Research usz@google.com\n\nLlion Jones∗ Google Research llion@google.com"

const attentionAbstract = "The dominant sequence transduction models are based on complex recurrent or convolutional neural networks that include an encoder and a decoder. We propose a new simple network architecture, the Transformer, based solely on attention mechanisms."

func TestCleanExcerpt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, in, want string }{
		{"title block only", vaswaniTitleBlock, ""},
		{"title block then abstract", vaswaniTitleBlock + "\n\n### Abstract\n\n" + attentionAbstract, attentionAbstract},
		{"heading and affiliation lines without emails", "# Deep Learning\n\nYann LeCun\n\nUniversity of Toronto\n\nWe show that depth helps.", "We show that depth helps."},
		{"abstract label on the first line", "Abstract. We study sparse attention.", "We study sparse attention."},
		{"abstract label with a dash", "Abstract — We study sparse attention.", "We study sparse attention."},
		{"inline email is removed", "Contact jane.doe@uni.example for data. We study sparse attention.", "Contact for data. We study sparse attention."},
		{"author line with an initial, as Exa returned it", "Aidan N. Gomez∗ † University of Toronto\n\n\n\n### Abstract\n\n" + attentionAbstract, attentionAbstract},
		{"several author lines with initials", "J. R. R. Smith\n\nMax Planck Institute for Informatics\n\n" + attentionAbstract, attentionAbstract},
		{"a real abstract is unchanged", attentionAbstract, attentionAbstract},
		{"a short first sentence is kept", "We propose X. It is fast.", "We propose X. It is fast."},
		{"wrapped lines of one sentence are kept", "We study how a model\nlearns to attend over long\ninputs without recurrence.", "We study how a model\nlearns to attend over long\ninputs without recurrence."},
		{"crlf line endings", "## Title\r\n\r\nA B\r\n\r\nWe study sparse attention.", "We study sparse attention."},
		// Scripts without letter case (#910 audit): a real abstract must survive.
		{"chinese abstract with a full stop", "本研究提出了一种基于注意力机制的新型网络结构。", "本研究提出了一种基于注意力机制的新型网络结构。"},
		{"chinese heading then abstract", "## 注意機構\n\n本研究では新しいモデルを提案する。", "本研究では新しいモデルを提案する。"},
		{"wrapped chinese abstract", "本研究提出了一种新型网络结构\n它完全基于注意力机制", "本研究提出了一种新型网络结构\n它完全基于注意力机制"},
		{"arabic abstract", "نقترح في هذه الورقة بنية جديدة للشبكات العصبية؟", "نقترح في هذه الورقة بنية جديدة للشبكات العصبية؟"},
		{"hindi abstract", "यह शोध एक नई तंत्रिका नेटवर्क संरचना प्रस्तुत करता है।", "यह शोध एक नई तंत्रिका नेटवर्क संरचना प्रस्तुत करता है।"},
		{"cyrillic title block then abstract", "## Внимание\n\nИван Петров\n\nМы предлагаем новую архитектуру сети.", "Мы предлагаем новую архитектуру сети."},
		// Grouped author emails, as ACL and IEEE papers print them.
		{"grouped email in a title block", "## Title\n\nAlice Smith, Bob Jones\nGoogle Inc. Mountain View\n{alice,bob}@cs.example.edu\nWe propose X.", "We propose X."},
		{"grouped email in prose", "Contact {alice, bob}@cs.example.edu for code.", "Contact for code."},
		// "Abstract" is a label only with punctuation or on its own line.
		{"abstract interpretation is prose", "Abstract interpretation is a theory of sound approximation of program semantics.", "Abstract interpretation is a theory of sound approximation of program semantics."},
		{"abstract syntax trees is prose", "Abstract syntax trees are the core data structure of compilers.", "Abstract syntax trees are the core data structure of compilers."},
		{"abstract-level is prose", "Abstract-level reasoning helps planning.", "Abstract-level reasoning helps planning."},
		{"abstract with a colon is a label", "Abstract: We study sparse attention.", "We study sparse attention."},
		// Digits and symbols are not capitalized words.
		{"opening sentence that starts with digits", "Title\nAlice Smith\nIn 2019, 45% of 1,200 US adults\nreported poor sleep.", "In 2019, 45% of 1,200 US adults\nreported poor sleep."},
		// Author and affiliation lines that end in an initial or an abbreviation.
		{"author line ending in an initial", "## Title\n\nAshish Vaswani, Noam Shazeer, Aidan N.\nGoogle Brain\nWe propose X.", "We propose X."},
		{"affiliation with Inc. and Univ.", "## Title\n\nAlice Smith\nAcme Inc. Mountain View\nUniv. Toronto Dept. Computer Science\n\nWe propose X.", "We propose X."},
		{"empty", "", ""},
		{"only whitespace and marks", "  \n ## \n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := cleanExcerpt(tc.in)
			if got != tc.want {
				t.Errorf("cleanExcerpt(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if strings.Contains(got, "@") && !strings.Contains(tc.in, "@") {
				t.Errorf("result has an @ the input did not: %q", got)
			}
		})
	}
}

// TestExaScholarlyAbstractIsNotATitleBlock (#909): an Exa highlight that is the
// top of a PDF must not become the abstract, and no email may reach it.
func TestExaScholarlyAbstractIsNotATitleBlock(t *testing.T) {
	p, _ := newExaTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := json.Marshal(map[string]any{"results": []map[string]any{
			{"title": "Attention Is All You Need", "url": "https://arxiv.org/abs/1706.03762", "highlights": []string{vaswaniTitleBlock}},
			{"title": "With abstract", "url": "https://example.org/a", "highlights": []string{vaswaniTitleBlock + "\n\nAbstract\n\n" + attentionAbstract}},
			{"title": "Plain", "url": "https://example.org/b", "highlights": []string{attentionAbstract}},
		}})
		_, _ = w.Write(body)
	})
	results, err := p.Scholarly(context.Background(), AcademicSearchParams{Query: "attention", NumResults: 5})
	if err != nil || len(results) != 3 {
		t.Fatalf("err = %v, results = %d, want 3", err, len(results))
	}
	if results[0].Abstract != "" {
		t.Errorf("title-block highlight became the abstract: %q", results[0].Abstract)
	}
	if results[1].Abstract != attentionAbstract {
		t.Errorf("abstract after a title block = %q, want only the abstract", results[1].Abstract)
	}
	if results[2].Abstract != attentionAbstract {
		t.Errorf("plain abstract changed: %q", results[2].Abstract)
	}
	for i, r := range results {
		if strings.Contains(r.Abstract, "@") {
			t.Errorf("result %d: abstract holds an email: %q", i, r.Abstract)
		}
	}
}

// TestCOREFullTextFallbackIsCleaned (#909): CORE uses the start of the full text
// when it has no abstract. That start is often a title block.
func TestCOREFullTextFallbackIsCleaned(t *testing.T) {
	body, _ := json.Marshal(map[string]any{"results": []map[string]any{
		{"title": "Only Title Block", "doi": "10.1/a", "fullText": vaswaniTitleBlock},
		{"title": "Title Block Then Text", "doi": "10.1/b", "fullText": vaswaniTitleBlock + "\n\n" + attentionAbstract},
	}})
	p := newCORETestProvider(t, "", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) })
	res, err := p.Scholarly(context.Background(), AcademicSearchParams{Query: "x", NumResults: 5})
	if err != nil || len(res) != 2 {
		t.Fatalf("err = %v, results = %d, want 2", err, len(res))
	}
	if res[0].Abstract != "" {
		t.Errorf("title block became the abstract: %q", res[0].Abstract)
	}
	if res[1].Abstract != attentionAbstract {
		t.Errorf("abstract = %q, want the text after the title block", res[1].Abstract)
	}
}

// TestAbstractCap (#909): every academic provider cuts at maxAbstractRunes,
// adds "...", and never cuts inside a character. A shorter abstract is kept
// whole. The old cap was 500, so a 1,200-rune abstract used to be cut.
func TestAbstractCap(t *testing.T) {
	t.Parallel()
	if maxAbstractRunes != 1500 {
		t.Fatalf("maxAbstractRunes = %d, want 1500", maxAbstractRunes)
	}
	cut := func(s string) string { return s2Paper{Abstract: s}.toAcademicResult().Abstract }

	mid := strings.Repeat("a", 1200)
	if got := cut(mid); got != mid {
		t.Errorf("a 1,200-rune abstract was changed (%d runes)", len([]rune(got)))
	}
	exact := strings.Repeat("a", maxAbstractRunes)
	if got := cut(exact); got != exact {
		t.Errorf("an abstract at the cap was changed (%d runes)", len([]rune(got)))
	}
	long := strings.Repeat("a", maxAbstractRunes+1)
	if got := cut(long); got != strings.Repeat("a", maxAbstractRunes)+"..." {
		t.Errorf("a %d-rune abstract = %d runes, want %d plus ...", maxAbstractRunes+1, len([]rune(got)), maxAbstractRunes)
	}
	cjk := strings.Repeat("日本語", 600)
	got := cut(cjk)
	if want := string([]rune(cjk)[:maxAbstractRunes]) + "..."; got != want {
		t.Errorf("CJK abstract cut inside a character or at the wrong length: %d runes", len([]rune(got)))
	}
}
