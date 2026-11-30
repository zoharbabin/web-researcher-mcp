package documents

import (
	"fmt"
	"strings"
	"testing"
)

// buildRawPDF writes objs as objects 1..n of a PDF (object 1 is the catalog)
// and returns the bytes. The cross-reference table is computed.
func buildRawPDF(objs []string) []byte {
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return []byte(b.String())
}

// buildFontPDF builds a one-page PDF with the given font dictionaries as /F1,
// /F2, ... and the given content stream.
func buildFontPDF(content string, fonts ...string) []byte {
	return buildFontPDFWith(content, fonts)
}

// buildFontPDFWith is buildFontPDF plus extra objects, numbered after the
// fonts (object 5+len(fonts) onward).
func buildFontPDFWith(content string, fonts []string, extra ...string) []byte {
	var res strings.Builder
	for i := range fonts {
		fmt.Fprintf(&res, "/F%d %d 0 R ", i+1, i+5)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << " + res.String() + ">> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
	}
	return buildRawPDF(append(append(objs, fonts...), extra...))
}

// texFont is a Type1 font dictionary with no /Encoding and no /ToUnicode, as
// pdfTeX writes a Computer Modern font that uses its built-in encoding.
func texFont(baseFont string) string {
	return "<< /Type /Font /Subtype /Type1 /BaseFont /" + baseFont + " >>"
}

func extractText(t *testing.T, data []byte) string {
	t.Helper()
	text, _, err := parsePDF(nil, int64(len(data)), data)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TeX fonts without a ToUnicode map or an /Encoding: math symbols and the
// opening double quote map by the font's own encoding (OT1, OML, OMS, OMX).
func TestParsePDF_TeXBuiltInEncodings(t *testing.T) {
	t.Parallel()
	content := strings.Join([]string{
		"BT 12 TL 72 700 Td",
		`/F1 12 Tf (He said \134hello\042 and \014nd 1\1732.) Tj T*`,
		`/F1 12 Tf (3 ) Tj /F2 12 Tf (\002) Tj /F1 12 Tf ( 4 ) Tj /F2 12 Tf (\000) Tj /F1 12 Tf ( 5 ) Tj /F2 12 Tf (\024) Tj`,
		`/F1 12 Tf ( 6 ) Tj /F2 12 Tf (\025) Tj /F1 12 Tf ( 7 ) Tj /F2 12 Tf (\006) Tj /F1 12 Tf ( 8 ) Tj /F2 12 Tf (\062) Tj /F1 12 Tf ( 9) Tj T*`,
		`/F3 12 Tf (\013) Tj /F1 12 Tf ( ) Tj /F3 12 Tf (\014) Tj T*`,
		`/F4 12 Tf (\120) Tj /F1 12 Tf ( ) Tj /F4 12 Tf (\121) Tj`,
		"ET",
	}, "\n")
	data := buildFontPDF(content,
		texFont("ABCDEF+CMR10"), texFont("ABCDEF+CMSY10"), texFont("ABCDEF+CMMI10"), texFont("ABCDEF+CMEX10"))
	got := extractText(t, data)
	for _, want := range []string{
		"He said “hello” and find 1–2.",
		"3 × 4 − 5 ≤ 6 ≥ 7 ± 8 ∈ 9",
		"α β",
		"∑ ∏",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("text %q does not contain %q", got, want)
		}
	}
	for _, r := range got {
		if r < 0x20 && r != '\n' {
			t.Errorf("text %q has control character %U", got, r)
		}
	}
	if strings.Contains(got, `\`) {
		t.Errorf("text %q still has a backslash", got)
	}
}

// A code the font's /Differences names is decoded from that name, not from the
// built-in table: here code 92 is a real backslash and code 2 is a Greek letter.
func TestParsePDF_TeXFontDifferencesWin(t *testing.T) {
	t.Parallel()
	font := "<< /Type /Font /Subtype /Type1 /BaseFont /ABCDEF+CMR10 /Encoding << /Type /Encoding /Differences [2 /alpha 92 /backslash] >> >>"
	data := buildFontPDF(`BT /F1 12 Tf 72 700 Td (a\134b \002 \014) Tj ET`, font)
	got := extractText(t, data)
	if want := `a\b α fi`; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// A font that names a base encoding keeps ASCII as ASCII.
func TestParsePDF_TeXFontWithBaseEncodingKeepsASCII(t *testing.T) {
	t.Parallel()
	font := "<< /Type /Font /Subtype /Type1 /BaseFont /ABCDEF+CMR10 /Encoding /WinAnsiEncoding >>"
	data := buildFontPDF(`BT /F1 12 Tf 72 700 Td (a\134b {x}) Tj ET`, font)
	if got, want := extractText(t, data), `a\b {x}`; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// A font with a ToUnicode map is never remapped, and a font that is not a
// Computer Modern family keeps the foldTeXLigatures fallback.
func TestParsePDF_TeXFix_SkipsOtherFonts(t *testing.T) {
	t.Parallel()
	cmap := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n" +
		"1 begincodespacerange <00> <FF> endcodespacerange\n" +
		"1 beginbfchar <02> <005A> endbfchar\nendcmap end end"
	withMap := "<< /Type /Font /Subtype /Type1 /BaseFont /ABCDEF+CMSY10 /ToUnicode 7 0 R >>"
	other := texFont("ABCDEF+SomeSerif")
	stream := fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(cmap), cmap)
	data := buildFontPDFWith(`BT 12 TL 72 700 Td /F1 12 Tf (\002) Tj T* /F2 12 Tf (\014nd) Tj ET`,
		[]string{withMap, other}, stream)
	got := extractText(t, data)
	if !strings.Contains(got, "Z") || strings.Contains(got, "−") {
		t.Errorf("font with ToUnicode was remapped: %q", got)
	}
	if !strings.Contains(got, "find") {
		t.Errorf("fallback ligature fold lost: %q", got)
	}
}

func TestTexEncodingFor(t *testing.T) {
	t.Parallel()
	cases := map[string]*texEncoding{
		"ABCDEF+CMR10":     &ot1Encoding,
		"ABCDEF+CMBX12":    &ot1Encoding,
		"CMTI10":           &ot1Encoding,
		"ABCDEF+CMMI10":    &omlEncoding,
		"ABCDEF+CMSY8":     &omsEncoding,
		"ABCDEF+CMEX10":    &omxEncoding,
		"ABCDEF+CMTT10":    nil, // typewriter: ASCII is real
		"ABCDEF+Helvetica": nil,
		"":                 nil,
	}
	for name, want := range cases {
		if got := texEncodingFor(name); got != want {
			t.Errorf("texEncodingFor(%q) = %p, want %p", name, got, want)
		}
	}
}
