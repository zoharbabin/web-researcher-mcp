package documents

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/razvandimescu/gopdf/pdf"
)

// Column-detection tuning. These stay well above ordinary word/sentence
// spacing so single-column pages (the overwhelming common case) never trip
// a false column split — see detectColumnBands for the invariants each
// constant protects.
const (
	// columnRowYTolerance mirrors the vendored library's own lineYTolerance
	// (pdf/text.go): how far apart two spans' baselines may sit and still
	// be read as the same physical row. Using the same value means the
	// "rows" analyzed here are exactly the rows BuildLines would otherwise
	// merge into one bogus line across a column boundary.
	columnRowYTolerance = 1.0
	// columnRowGapMinAbs is the minimum horizontal gap (points) within a
	// single row for that gap to be considered as a candidate column
	// gutter, rather than ordinary inter-word spacing (justified text
	// rarely stretches a single gap this wide in body-sized fonts).
	columnRowGapMinAbs = 15.0
	// columnGutterClusterTol is how close two rows' candidate gutter
	// midpoints must be (points) to count as evidence for the same
	// physical gutter.
	columnGutterClusterTol = 12.0
	// columnGutterClusterMaxDrift caps how far a cluster's running-mean
	// gutter position may end up from the anchor point (the first row's
	// midpoint) that created it. Matching still happens against the
	// running mean, not the anchor, so the cluster can absorb the ordinary
	// row-to-row jitter that estimateSpanEnd's line-length-based
	// approximation introduces (different text per row estimates a
	// slightly different gap midpoint even at a fixed physical gutter).
	// Without this cap, a chain of small steps that each individually
	// clears columnGutterClusterTol could walk the mean arbitrarily far
	// from where the cluster actually started.
	columnGutterClusterMaxDrift = columnGutterClusterTol * 4
	// columnMinLineCount is the minimum number of rows that must agree on
	// the same gutter position before it is trusted as a real column
	// boundary, and the minimum non-blank spans any resulting band must
	// contain to be kept. A handful of coincidentally wide word-gaps
	// scattered around a single-column page — at inconsistent X
	// positions — must not be able to manufacture a false column split.
	columnMinLineCount = 5
	// columnMaxClusters caps the number of distinct gap-position clusters
	// tracked while scanning a page. Real documents never need more than a
	// handful — even a busy multi-column layout rarely exceeds a few real
	// gutters — so this only ever engages on adversarial input crafted to
	// maximize the number of mutually non-clustering gaps (e.g. a page of
	// manufactured text spans, each placed to avoid matching any prior
	// cluster). Without it, the per-gap cluster scan below is unbounded:
	// each non-matching gap grows the cluster list, so a page with N such
	// gaps costs O(N^2). documents.Parse runs on untrusted, remotely
	// fetched PDF bytes (up to MaxDocumentBytes, default 50MB) with no
	// timeout wrapping the parse itself, so unbounded CPU cost here is a
	// real resource-exhaustion risk, not just a theoretical one. Capping
	// cluster count bounds total cost to O(N * columnMaxClusters) —
	// linear in the input — while still giving any real column layout
	// far more headroom than it could ever use.
	columnMaxClusters = 64
)

// ligatures folds the Latin ligature glyphs (U+FB00 to U+FB06) that PDF fonts
// emit into plain letters, so a word such as "fine-tuned" can be found by text
// search.
var ligatures = strings.NewReplacer(
	"\ufb00", "ff",
	"\ufb01", "fi",
	"\ufb02", "fl",
	"\ufb03", "ffi",
	"\ufb04", "ffl",
	"\ufb05", "st", // long s + t
	"\ufb06", "st",
)

// foldTeXLigatures replaces the raw control characters that TeX fonts (OT1
// encoding) use for ligatures when a PDF carries no ToUnicode map: 0x0B ff,
// 0x0C fi, 0x0E ffi, 0x0F ffl. These are never real text, so they always fold.
// 0x0D is "fl" in a text font but also a circle symbol (as in the (c) mark), so
// it folds only when two letters follow, as in "flow" and not "\rc 2014".
func foldTeXLigatures(text string) string {
	if !strings.ContainsAny(text, "\x0b\x0c\x0d\x0e\x0f") {
		return text
	}
	runes := []rune(text)
	var sb strings.Builder
	sb.Grow(len(text) + 8)
	for i, r := range runes {
		switch r {
		case 0x0b:
			sb.WriteString("ff")
		case 0x0c:
			sb.WriteString("fi")
		case 0x0e:
			sb.WriteString("ffi")
		case 0x0f:
			sb.WriteString("ffl")
		case 0x0d:
			if i+2 < len(runes) && unicode.IsLetter(runes[i+1]) && unicode.IsLetter(runes[i+2]) {
				sb.WriteString("fl")
			} else {
				sb.WriteRune(r)
			}
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func parsePDF(_ io.ReaderAt, size int64, data []byte) (string, Metadata, error) {
	meta := Metadata{
		FileSize: size,
	}

	if len(data) < 4 || string(data[:4]) != "%PDF" {
		return "", meta, fmt.Errorf("not a valid PDF file")
	}

	doc, err := pdf.OpenBytes(data)
	if err != nil {
		return "", meta, fmt.Errorf("failed to parse PDF: %w", err)
	}

	meta.PageCount = doc.NumPages()

	// A second reader gives access to each page's font dictionaries, which
	// the Document does not expose. Without it the TeX font fix is skipped.
	var fontReader *pdf.Reader
	var fontPages []pdf.Dict
	if r, err := pdf.Open(data); err == nil {
		if pages, err := r.Pages(); err == nil {
			fontReader, fontPages = r, pages
		}
	}

	var sb strings.Builder
	for i := 0; i < doc.NumPages(); i++ {
		page := doc.Page(i)
		if page == nil {
			continue
		}
		spans, err := page.TextSpans()
		if err != nil {
			return "", meta, fmt.Errorf("failed to extract page %d text: %w", i, err)
		}
		if fontReader != nil && i < len(fontPages) {
			if fixes := texFontFixes(fontReader, fontPages[i]); fixes != nil {
				for j := range spans {
					if fix, ok := fixes[spans[j].Font]; ok {
						spans[j].Text = fix.apply(spans[j].Text)
					}
				}
			}
		}
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(pageTextInReadingOrder(spans))
	}

	text := foldTeXLigatures(ligatures.Replace(sb.String()))
	if strings.TrimSpace(text) == "" {
		// A PDF with pages but no text layer (scanned images) parses fine: return
		// empty text with the page count so the caller can say so (#828).
		if meta.PageCount > 0 {
			return "", meta, nil
		}
		return "", meta, fmt.Errorf("no extractable text in PDF (may be image-based)")
	}

	return text, meta, nil
}

// pageTextInReadingOrder reconstructs a page's text, correcting for
// multi-column layouts. When detectColumnBands finds no clear, well
// supported column gutter (the common single-column case), this produces
// byte-identical output to the library's own Page.Text() — spans are
// passed through to pdf.BuildLines unmodified, in their original order.
//
// Side-margin text (see splitMarginSpans) is read after the body, so a stamp
// running along the page edge never lands inside a sentence.
func pageTextInReadingOrder(spans []pdf.TextSpan) string {
	spans, margin := splitMarginSpans(spans)
	body := bodyTextInReadingOrder(spans)
	if len(margin) == 0 {
		return body
	}
	marginText := joinLines(pdf.BuildLines(margin))
	if body == "" {
		return marginText
	}
	return body + "\n" + marginText
}

func bodyTextInReadingOrder(spans []pdf.TextSpan) string {
	bands := detectColumnBands(spans)
	if bands == nil {
		return joinLines(pdf.BuildLines(spans))
	}

	var sb strings.Builder
	for i, band := range bands {
		if i > 0 && sb.Len() > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(joinLines(pdf.BuildLines(band)))
	}
	return sb.String()
}

// marginMaxShare is the largest share of a page's text that may run vertically
// and still count as margin text. A page set sideways (a landscape table, or a
// page with /Rotate) has most of its text running vertically; that is the
// body, not a margin.
const marginMaxShare = 0.5

// isVerticalSpan reports whether a span's baseline runs up or down the page
// instead of across it. The library records where the pen ended (EndX) but
// does not expose the angle, so vertical text is non-blank text whose end sits
// at its start in X.
func isVerticalSpan(s pdf.TextSpan) bool {
	return s.EndX != 0 && s.FontSize > 0 &&
		strings.TrimSpace(s.Text) != "" &&
		math.Abs(s.EndX-s.X) < 0.1*s.FontSize
}

// splitMarginSpans separates text that runs vertically, such as the arXiv
// stamp along the page edge, from the page body. It returns spans unchanged
// and a nil margin when the page has no vertical text, or when vertical text
// is most of the page (a sideways page).
func splitMarginSpans(spans []pdf.TextSpan) (body, margin []pdf.TextSpan) {
	var vertical, total int
	for _, s := range spans {
		n := utf8.RuneCountInString(strings.TrimSpace(s.Text))
		total += n
		if isVerticalSpan(s) {
			vertical += n
		}
	}
	if vertical == 0 || float64(vertical) >= marginMaxShare*float64(total) {
		return spans, nil
	}
	body = make([]pdf.TextSpan, 0, len(spans))
	for _, s := range spans {
		if isVerticalSpan(s) {
			margin = append(margin, s)
		} else {
			body = append(body, s)
		}
	}
	return body, margin
}

// joinLines joins a page's lines with newlines, as gopdf's own pdf.Page.Text()
// does, with one change: a line that ends in a hyphen after a letter and is
// followed by a line that starts with a lowercase letter is a word split at a
// line break ("fine-" then "tuned"). Those two lines join into one word with
// the hyphen kept ("fine-tuned"), so the word is not left as "fine- tuned".
// The hyphen stays because "fine-" could be a real compound or a split word.
func joinLines(lines []pdf.TextLine) string {
	var sb strings.Builder
	for i, line := range lines {
		if i > 0 && !splitsWordAtHyphen(lines[i-1].Text, line.Text) {
			sb.WriteString("\n")
		}
		sb.WriteString(line.Text)
	}
	return sb.String()
}

// splitsWordAtHyphen reports whether prev ends in "<letter>-" and next starts
// with a lowercase letter.
func splitsWordAtHyphen(prev, next string) bool {
	if !strings.HasSuffix(prev, "-") {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(prev[:len(prev)-1])
	first, _ := utf8.DecodeRuneInString(next)
	return unicode.IsLetter(before) && unicode.IsLower(first)
}

// detectColumnBands partitions a page's text spans into left-to-right
// reading columns (nil = single column, no split needed — the correct
// outcome for the vast majority of PDFs).
//
// It works row by row, not on the page as a whole. For each physical row
// (spans within columnRowYTolerance of the same Y — exactly the grouping
// pdf.BuildLines uses, which is the mechanism that interleaves two
// columns' spans into one bogus line in the first place), it collects
// every internal horizontal gap wide enough to plausibly be a gutter
// (columnRowGapMinAbs — well above ordinary word spacing, so this filters
// out justified-text stretch, not just tunes to one page). A real column
// gutter leaves a strip of the page with nothing printed in it, so a row
// with content in N columns has (at least) N-1 such gaps; capturing all of
// them, not just the widest, is what lets a 3+-column row register
// evidence for every one of its gutters instead of just one.
//
// A single wide gap proves nothing on its own — one long single-column
// sentence with uneven spacing can produce one. The real signal is
// consistency: a genuine gutter produces a wide gap, at very nearly the
// same X, on many rows across the page. Gaps from ordinary spacing
// variance land at essentially random X positions and never cluster.
// Requiring columnMinLineCount independent rows to agree on the same
// gutter position is what tells the two apart, and is the guarantee that
// single-column pages are unaffected. A cluster's reported gutter position
// is a running mean of its member rows' midpoints — needed because
// estimateSpanEnd's line-length-based approximation puts the apparent
// midpoint at a slightly different X per row even at one fixed physical
// gutter — but columnGutterClusterMaxDrift bounds how far that mean may
// end up from the row that first created the cluster, so this row-to-row
// jitter tolerance can't be chained into unbounded drift.
//
// A row is only split across the resulting bands if it has its own
// supporting gap at every established gutter; a row that has content
// spanning across a gutter with no gap there (a title, header, footer, or
// table row crossing the column boundary) is kept intact in a single band
// instead, so partitioning never tears a full-width element apart
// mid-sentence.
func detectColumnBands(spans []pdf.TextSpan) [][]pdf.TextSpan {
	rows := groupSpansIntoRows(spans)
	if len(rows) < columnMinLineCount*2 {
		return nil // not enough rows on the page to trust a column split
	}

	type gutterCluster struct {
		anchor float64 // first row's gap midpoint that created this cluster — see columnGutterClusterMaxDrift
		x      float64 // running centroid of member rows' gap midpoints, reported as the final gutter position
		count  int
	}
	var clusters []gutterCluster

	// rowGapMids[i] holds every gutter-sized gap midpoint found on rows[i].
	// Capturing all of them, not just the widest, is what makes 3+-column
	// detection possible: a 3-column row has two real gutters, and both
	// must be able to accumulate cluster evidence. It's also reused below,
	// once gutters are finalized, to tell a genuine per-column row apart
	// from a full-width row that happens to have its own wide gaps (e.g. a
	// justified table row) but not at the established gutter positions.
	rowGapMids := make([][]float64, len(rows))

	for ri, row := range rows {
		nb := nonBlankSortedByX(row)
		if len(nb) < 2 {
			continue // nothing to compare a gap against on this row
		}

		var mids []float64
		for i := 1; i < len(nb); i++ {
			end := estimateSpanEnd(nb[i-1])
			if gap := nb[i].X - end; gap >= columnRowGapMinAbs {
				mids = append(mids, (end+nb[i].X)/2)
			}
		}
		rowGapMids[ri] = mids

		for _, mid := range mids {
			matched := false
			for i := range clusters {
				c := &clusters[i]
				if math.Abs(c.x-mid) <= columnGutterClusterTol && math.Abs(c.anchor-mid) <= columnGutterClusterMaxDrift {
					c.x = (c.x*float64(c.count) + mid) / float64(c.count+1)
					c.count++
					matched = true
					break
				}
			}
			if !matched && len(clusters) < columnMaxClusters {
				clusters = append(clusters, gutterCluster{anchor: mid, x: mid, count: 1})
			}
			// else: cap reached (or matched above) — either way this gap
			// cannot manufacture a new, unbounded-cost cluster.
		}
	}

	var gutters []float64
	for _, c := range clusters {
		if c.count >= columnMinLineCount {
			gutters = append(gutters, c.x)
		}
	}
	if len(gutters) == 0 {
		return nil // no gutter position consistently supported: single column
	}
	sort.Float64s(gutters)

	bandOf := func(x float64) int {
		band := 0
		for _, g := range gutters {
			if x >= g {
				band++
			}
		}
		return band
	}

	// rowSpansAllGutters reports whether row ri has its own supporting gap
	// near every established gutter. A genuine per-column row does; a
	// full-width row (title, header, footer, table row) spanning across a
	// column boundary does not, since nothing separates its content there.
	// Uses columnGutterClusterMaxDrift, not columnGutterClusterTol: a row
	// whose own raw midpoint sits at the jittery edge of the cluster (close
	// enough to have been absorbed by the running mean earlier, or later,
	// in the same chain) must still count as supporting the gutter it
	// helped establish, even if it happens to be more than one tolerance
	// window away from the cluster's final reported mean.
	rowSpansAllGutters := func(ri int) bool {
		for _, g := range gutters {
			found := false
			for _, mid := range rowGapMids[ri] {
				if math.Abs(mid-g) <= columnGutterClusterMaxDrift {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}

	bands := make([][]pdf.TextSpan, len(gutters)+1)
	for ri, row := range rows {
		if rowSpansAllGutters(ri) {
			for _, s := range row {
				b := bandOf(s.X)
				bands[b] = append(bands[b], s)
			}
			continue
		}
		// Splitting this row by individual span X would tear a full-width
		// element apart mid-sentence across bands, so keep it intact in a
		// single band instead of partitioning it like a genuine per-column
		// row.
		b := 0
		if nb := nonBlankSortedByX(row); len(nb) > 0 {
			b = bandOf(nb[0].X)
		}
		bands[b] = append(bands[b], row...)
	}

	// Verify every resulting band is genuinely well-populated. A sparse
	// band means this split does not represent real reading columns —
	// fall back to the unmodified single-pass behavior rather than risk
	// fracturing prose that only looked like it had a second column.
	for _, b := range bands {
		nonBlankInBand := 0
		for _, s := range b {
			if strings.TrimSpace(s.Text) != "" {
				nonBlankInBand++
			}
		}
		if nonBlankInBand < columnMinLineCount {
			return nil
		}
	}

	return bands
}

// nonBlankSortedByX returns row's non-blank spans, sorted left to right.
func nonBlankSortedByX(row []pdf.TextSpan) []pdf.TextSpan {
	nb := make([]pdf.TextSpan, 0, len(row))
	for _, s := range row {
		if strings.TrimSpace(s.Text) != "" {
			nb = append(nb, s)
		}
	}
	sort.Slice(nb, func(i, j int) bool { return nb[i].X < nb[j].X })
	return nb
}

// groupSpansIntoRows clusters spans into physical rows by Y coordinate,
// using the same tolerance and top-to-bottom ordering as the vendored
// library's BuildLines, without pdf.BuildLines's cross-column X-merge —
// spans within a row are kept as a plain slice, not joined into text, so
// each row's own internal gaps stay inspectable.
func groupSpansIntoRows(spans []pdf.TextSpan) [][]pdf.TextSpan {
	if len(spans) == 0 {
		return nil
	}
	sorted := make([]pdf.TextSpan, len(spans))
	copy(sorted, spans)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Y > sorted[j].Y })

	var rows [][]pdf.TextSpan
	var current []pdf.TextSpan
	currentY := sorted[0].Y
	for _, s := range sorted {
		if len(current) > 0 && math.Abs(s.Y-currentY) > columnRowYTolerance {
			rows = append(rows, current)
			current = nil
		}
		if len(current) == 0 {
			currentY = s.Y
		}
		current = append(current, s)
	}
	if len(current) > 0 {
		rows = append(rows, current)
	}
	return rows
}

// estimateSpanEnd mirrors the vendored library's private spanEnd fallback
// (pdf/text.go) for spans that did not record an explicit EndX.
func estimateSpanEnd(s pdf.TextSpan) float64 {
	if s.EndX > s.X {
		return s.EndX
	}
	return s.X + float64(utf8.RuneCountInString(s.Text))*s.FontSize*0.5
}
