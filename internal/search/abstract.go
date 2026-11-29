package search

import (
	"regexp"
	"strings"
	"unicode"
)

// maxAbstractRunes is the longest abstract an academic provider returns. Most
// real abstracts run 900 to 1,800 characters, so this keeps nearly all of them
// whole. Ten results stay near 15 KB, under the large-result threshold. A cut
// abstract ends in "...", the sign that the paper has more: agents read the
// whole paper with paper_fulltext.
const maxAbstractRunes = 1500

// maxFrontMatterWords is the longest line still treated as an author or
// affiliation line.
const maxFrontMatterWords = 12

// nameConnectors are lowercase words that sit inside names and affiliations.
var nameConnectors = map[string]bool{
	"of": true, "and": true, "for": true, "the": true, "at": true, "in": true,
	"de": true, "del": true, "der": true, "di": true, "du": true, "la": true,
	"le": true, "van": true, "von": true, "&": true,
}

var (
	// emailPattern also matches the grouped form, {alice,bob}@host, that ACL and
	// IEEE papers print.
	emailPattern = regexp.MustCompile(`(?:\{[^{}@\n]{1,200}\}|[A-Za-z0-9._%+\-]+)@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	headingLine  = regexp.MustCompile(`^\s{0,3}#{1,6}(\s|$)`)
	// abstractTag is the label "Abstract:" or "Abstract." or "Abstract —". The
	// word at the start of prose ("Abstract interpretation is...") is not one.
	abstractTag = regexp.MustCompile(`(?i)^abstract(?:\s*[:.—–]\s*|\s+[—–-]\s+)`)
	// sentenceEnd matches a line that ends a sentence, or holds a break between
	// two sentences, including the full stops of CJK, Arabic and Devanagari text.
	sentenceEnd = regexp.MustCompile(`[.!?。！？｡।॥؟…]\s*$|[a-z0-9)][.!?]\s+[A-Z"“(]|[。！？｡।॥؟]`)
	// nameDots are the periods in names and affiliations that do not end a
	// sentence: an initial ("Aidan N."), and common abbreviations ("Inc.",
	// "Univ.", "Dept.").
	nameDots = regexp.MustCompile(`\b(?:[A-Z]|Inc|Ltd|Corp|Co|Univ|Dept|Inst|Labs?|Jr|Sr|Dr|Prof|Mr|Mrs|Ms)\.`)
)

// cleanExcerpt turns a page excerpt that starts at the top of a paper into text
// that can stand in for an abstract. It drops the front matter that comes
// first: Markdown headings, author lines with an email address, and short lines
// made only of names, affiliations or marks. It keeps everything from the first
// sentence on, removes any email address left in it, and drops a leading
// "Abstract" label. It returns "" when nothing readable is left. Text that
// already starts with a sentence is returned as it is.
func cleanExcerpt(s string) string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if emailPattern.MatchString(l) {
			// A line that is only a name, an affiliation and an email is an
			// author line. Prose that mentions an email keeps its text.
			l = strings.Join(strings.Fields(emailPattern.ReplaceAllString(l, "")), " ")
			if isFrontMatter(l) {
				continue
			}
		}
		lines = append(lines, l)
	}
	i := 0
	for i < len(lines) && isFrontMatter(lines[i]) {
		i++
	}
	rest := strings.TrimSpace(emailPattern.ReplaceAllString(strings.Join(lines[i:], "\n"), ""))
	rest = strings.TrimSpace(abstractTag.ReplaceAllString(rest, ""))
	return rest
}

// isFrontMatter reports whether a line is part of a title block: blank, a
// Markdown heading, the word "Abstract", or a short line of mostly capitalized
// words with no sentence punctuation (author names, affiliations).
func isFrontMatter(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || headingLine.MatchString(line) {
		return true
	}
	if strings.EqualFold(strings.Trim(t, "*_#:.—–- "), "abstract") {
		return true
	}
	if sentenceEnd.MatchString(nameDots.ReplaceAllString(t, "")) {
		return false
	}
	words := strings.Fields(t)
	if len(words) > maxFrontMatterWords {
		return false
	}
	counted, capitalized := 0, 0
	for _, w := range words {
		if nameConnectors[strings.ToLower(w)] {
			continue // "University of Toronto", "Max Planck Institut fur ..."
		}
		r := []rune(w)[0]
		if !unicode.IsLetter(r) {
			continue // digits and marks: "2019", "45%", "∗"
		}
		counted++
		// Only an upper-case letter counts. A letter with no case (Chinese,
		// Arabic, Devanagari) is not a name marker, so prose in those scripts is
		// never taken for a title block.
		if unicode.IsUpper(r) {
			capitalized++
		}
	}
	return counted == 0 || capitalized*10 >= counted*7
}
