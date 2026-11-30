package documents

import (
	"fmt"
	"strings"
	"testing"

	"github.com/razvandimescu/gopdf/pdf"
)

// helvetica is a standard font, so no widths or encoding are needed.
const helvetica = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"

const arxivStamp = "arXiv:2401.00001v1 [cs.CL] 1 Jan 2024"

// textAt returns a content-stream text object drawing s at (x, y). A rotated
// matrix makes the baseline run up the page, as the arXiv stamp does.
func textAt(x, y float64, s string, rotated bool) string {
	if rotated {
		return fmt.Sprintf("BT /F1 10 Tf 0 1 -1 0 %g %g Tm (%s) Tj ET\n", x, y, s)
	}
	return fmt.Sprintf("BT /F1 10 Tf 1 0 0 1 %g %g Tm (%s) Tj ET\n", x, y, s)
}

func pageSpans(t *testing.T, data []byte) []pdf.TextSpan {
	t.Helper()
	doc, err := pdf.OpenBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := doc.Page(0).TextSpans()
	if err != nil {
		t.Fatal(err)
	}
	return spans
}

// A stamp that runs up the page edge starts between two body lines. It must
// not split the sentence there: it is read after the body.
func TestParsePDF_MarginStampAfterBody(t *testing.T) {
	t.Parallel()
	body := []string{
		"We train the model on a large corpus and",
		"report accuracy on three held-out sets. The",
		"results are stable across seeds and runs, and",
		"the largest gain comes from the new loss.",
		"Training takes two days on one machine and",
		"uses a fixed learning rate throughout.",
		"The code and data are released with the paper.",
	}
	var content strings.Builder
	y := 700.0
	for _, l := range body {
		content.WriteString(textAt(72, y, l, false))
		y -= 14
	}
	content.WriteString(textAt(30, 660, arxivStamp, true)) // starts mid-page, runs upward
	got := extractText(t, buildFontPDF(content.String(), helvetica))

	want := strings.Join(body, "\n") + "\n" + arxivStamp
	if got != want {
		t.Errorf("text = %q\nwant   %q", got, want)
	}
}

// A stamp does not disturb two-column reading order either.
func TestParsePDF_MarginStampWithTwoColumns(t *testing.T) {
	t.Parallel()
	var content strings.Builder
	y := 750.0
	var left, right []string
	for i := 0; i < 12; i++ {
		l := fmt.Sprintf("left column line number %02d has some words", i)
		r := fmt.Sprintf("right column line number %02d has other words", i)
		left, right = append(left, l), append(right, r)
		content.WriteString(textAt(50, y, l, false))
		content.WriteString(textAt(350, y, r, false))
		y -= 16
	}
	content.WriteString(textAt(25, 400, arxivStamp, true))
	got := extractText(t, buildFontPDF(content.String(), helvetica))

	want := strings.Join(left, "\n") + "\n" + strings.Join(right, "\n") + "\n" + arxivStamp
	if got != want {
		t.Errorf("text = %q\nwant   %q", got, want)
	}
}

// A page set sideways has most of its text running vertically. That is the
// body, so nothing is moved.
func TestSplitMarginSpans_SidewaysPageIsBody(t *testing.T) {
	t.Parallel()
	var content strings.Builder
	for i := 0; i < 6; i++ {
		content.WriteString(textAt(100+float64(i)*14, 100, fmt.Sprintf("sideways line %d of a landscape table", i), true))
	}
	body, margin := splitMarginSpans(pageSpans(t, buildFontPDF(content.String(), helvetica)))
	if len(margin) != 0 || len(body) != 6 {
		t.Errorf("sideways page split: %d body spans, %d margin spans", len(body), len(margin))
	}
}

func TestIsVerticalSpan(t *testing.T) {
	t.Parallel()
	data := buildFontPDF(textAt(72, 700, "level text", false)+textAt(30, 300, "vertical text", true), helvetica)
	var level, vertical int
	for _, s := range pageSpans(t, data) {
		if isVerticalSpan(s) {
			vertical++
		} else {
			level++
		}
	}
	if level != 1 || vertical != 1 {
		t.Errorf("level=%d vertical=%d, want 1 and 1", level, vertical)
	}
}
