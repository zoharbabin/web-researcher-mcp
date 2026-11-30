package documents

import (
	"regexp"
	"strings"

	"github.com/razvandimescu/gopdf/pdf"
)

// TeX fonts embedded without a ToUnicode map and without a full /Encoding use
// the font's built-in encoding: OT1 for text, OML for math italic, OMS for math
// symbols, OMX for large operators. The PDF library reads codes through the
// font's /Encoding and /Differences, but a code those do not name comes out as
// the raw byte, so a minus sign reads as 0x00 and an opening quote as a
// backslash. texFontFixes maps those leftover codes to Unicode, per font, by
// the font's own encoding (named in its BaseFont), so the result does not
// depend on guessing from the text.

// texEncoding is one TeX font encoding: code to replacement text.
type texEncoding struct {
	table map[byte]string
}

var (
	// OT1: Computer Modern text fonts (cmr, cmbx, cmti, cmsl, cmss, cmcsc).
	// cmtt is left out: its ASCII range is real ASCII.
	ot1Encoding = texEncoding{table: map[byte]string{
		0x00: "Γ", 0x01: "Δ", 0x02: "Θ", 0x03: "Λ", 0x04: "Ξ", 0x05: "Π",
		0x06: "Σ", 0x07: "Υ", 0x08: "Φ", 0x09: "Ψ", 0x0A: "Ω",
		0x0B: "ff", 0x0C: "fi", 0x0D: "fl", 0x0E: "ffi", 0x0F: "ffl",
		0x10: "ı", 0x11: "ȷ", 0x12: "`", 0x13: "´", 0x14: "ˇ", 0x15: "˘",
		0x16: "¯", 0x17: "˚", 0x18: "¸", 0x19: "ß", 0x1A: "æ", 0x1B: "œ",
		0x1C: "ø", 0x1D: "Æ", 0x1E: "Œ", 0x1F: "Ø",
		0x22: "”", 0x3C: "¡", 0x3E: "¿", 0x5C: "“", 0x5E: "ˆ", 0x5F: "˙",
		0x7B: "–", 0x7C: "—", 0x7D: "˝", 0x7E: "˜", 0x7F: "¨",
	}}

	// OML: math italic (cmmi).
	omlEncoding = texEncoding{table: map[byte]string{
		0x00: "Γ", 0x01: "Δ", 0x02: "Θ", 0x03: "Λ", 0x04: "Ξ", 0x05: "Π",
		0x06: "Σ", 0x07: "Υ", 0x08: "Φ", 0x09: "Ψ", 0x0A: "Ω",
		0x0B: "α", 0x0C: "β", 0x0D: "γ", 0x0E: "δ", 0x0F: "ϵ", 0x10: "ζ",
		0x11: "η", 0x12: "θ", 0x13: "ι", 0x14: "κ", 0x15: "λ", 0x16: "μ",
		0x17: "ν", 0x18: "ξ", 0x19: "π", 0x1A: "ρ", 0x1B: "σ", 0x1C: "τ",
		0x1D: "υ", 0x1E: "ϕ", 0x1F: "χ", 0x20: "ψ", 0x21: "ω", 0x22: "ε",
		0x23: "ϑ", 0x24: "ϖ", 0x25: "ϱ", 0x26: "ς", 0x27: "φ",
		0x3F: "⋆", 0x40: "∂",
		0x5B: "♭", 0x5C: "♮", 0x5D: "♯", 0x5E: "⌣", 0x5F: "⌢", 0x60: "ℓ",
		0x7B: "ı", 0x7C: "ȷ", 0x7D: "℘",
	}}

	// OMS: math symbols (cmsy).
	omsEncoding = texEncoding{table: map[byte]string{
		0x00: "−", 0x01: "·", 0x02: "×", 0x03: "∗", 0x04: "÷", 0x05: "⋄",
		0x06: "±", 0x07: "∓", 0x08: "⊕", 0x09: "⊖", 0x0A: "⊗", 0x0B: "⊘",
		0x0C: "⊙", 0x0D: "◯", 0x0E: "∘", 0x0F: "•",
		0x10: "≍", 0x11: "≡", 0x12: "⊆", 0x13: "⊇", 0x14: "≤", 0x15: "≥",
		0x16: "⪯", 0x17: "⪰", 0x18: "∼", 0x19: "≈", 0x1A: "⊂", 0x1B: "⊃",
		0x1C: "≪", 0x1D: "≫", 0x1E: "≺", 0x1F: "≻",
		0x20: "←", 0x21: "→", 0x22: "↑", 0x23: "↓", 0x24: "↔", 0x25: "↗",
		0x26: "↘", 0x27: "≃", 0x28: "⇐", 0x29: "⇒", 0x2A: "⇑", 0x2B: "⇓",
		0x2C: "⇔", 0x2D: "↖", 0x2E: "↙", 0x2F: "∝", 0x30: "′", 0x31: "∞",
		0x32: "∈", 0x33: "∋", 0x34: "△", 0x35: "▽", 0x36: "̸", 0x37: "↦",
		0x38: "∀", 0x39: "∃", 0x3A: "¬", 0x3B: "∅", 0x3C: "ℜ", 0x3D: "ℑ",
		0x3E: "⊤", 0x3F: "⊥", 0x40: "ℵ",
		0x5B: "∪", 0x5C: "∩", 0x5D: "⊎", 0x5E: "∧", 0x5F: "∨", 0x60: "⊢",
		0x61: "⊣", 0x62: "⌊", 0x63: "⌋", 0x64: "⌈", 0x65: "⌉", 0x66: "{",
		0x67: "}", 0x68: "⟨", 0x69: "⟩", 0x6A: "|", 0x6B: "‖", 0x6C: "↕",
		0x6D: "⇕", 0x6E: "\\", 0x6F: "≀", 0x70: "√", 0x71: "∐", 0x72: "∇",
		0x73: "∫", 0x74: "⊔", 0x75: "⊓", 0x76: "⊑", 0x77: "⊒", 0x78: "§",
		0x79: "†", 0x7A: "‡", 0x7B: "¶", 0x7C: "♣", 0x7D: "♦", 0x7E: "♥",
		0x7F: "♠",
	}}

	// OMX: math extension (cmex), the large operators.
	omxEncoding = texEncoding{table: map[byte]string{
		0x50: "∑", 0x51: "∏", 0x52: "∫", 0x53: "⋃", 0x54: "⋂", 0x55: "⊔",
		0x56: "⋁", 0x57: "⋀", 0x58: "∑", 0x59: "∏", 0x5A: "∫", 0x5B: "⋃",
		0x5C: "⋂", 0x5D: "⊔", 0x5E: "⋁", 0x5F: "⋀", 0x60: "∐", 0x61: "∐",
		0x70: "√", 0x71: "√", 0x72: "√", 0x73: "√", 0x74: "√",
	}}
)

// texSubsetPrefix is the six capital letters and plus sign that mark an
// embedded font subset ("ABCDEF+CMSY10").
var texSubsetPrefix = regexp.MustCompile(`^[A-Z]{6}\+`)

// texEncodingFor returns the TeX encoding a BaseFont name implies, or nil when
// the font is not a Computer Modern family font with a known encoding.
func texEncodingFor(baseFont string) *texEncoding {
	name := strings.ToUpper(texSubsetPrefix.ReplaceAllString(baseFont, ""))
	// Longest prefixes first: CMMI and CMSY must win over CMS, CMEX over CME.
	switch {
	case strings.HasPrefix(name, "CMMI"):
		return &omlEncoding
	case strings.HasPrefix(name, "CMSY"), strings.HasPrefix(name, "CMBSY"):
		return &omsEncoding
	case strings.HasPrefix(name, "CMEX"):
		return &omxEncoding
	}
	for _, p := range []string{"CMR", "CMBX", "CMTI", "CMSL", "CMSS", "CMCSC", "CMDUNH", "CMFIB"} {
		if strings.HasPrefix(name, p) {
			return &ot1Encoding
		}
	}
	return nil
}

// texFontFix remaps the codes a TeX font's own /Encoding leaves unnamed.
type texFontFix struct {
	enc *texEncoding
	// named holds the codes the font's /Differences names, which the PDF
	// library has already decoded. Printable ASCII codes in it are never
	// remapped.
	named map[byte]bool
	// hasBase is true when the font's /Encoding names a base encoding, such as
	// WinAnsiEncoding. Then printable ASCII codes are as that encoding says.
	hasBase bool
}

// apply remaps text drawn in the font. Control codes (below 0x20) are never
// decoded by the PDF library, so they always map. A printable ASCII code maps
// only when the font's /Encoding does not name it.
func (f texFontFix) apply(text string) string {
	if !f.mayChange(text) {
		return text
	}
	var sb strings.Builder
	sb.Grow(len(text) + 8)
	for _, r := range text {
		if r < 0x80 {
			code := byte(r) // #nosec G115 -- guarded by r < 0x80, so it always fits a byte
			if rep, ok := f.enc.table[code]; ok && (code < 0x20 || (!f.hasBase && !f.named[code])) {
				sb.WriteString(rep)
				continue
			}
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// mayChange is a cheap pre-check so unaffected spans are not rebuilt.
func (f texFontFix) mayChange(text string) bool {
	for i := 0; i < len(text); i++ {
		if _, ok := f.enc.table[text[i]]; ok {
			return true
		}
	}
	return false
}

// texFontFixes returns, by font resource name, the fixes for a page's TeX fonts
// that carry no ToUnicode map. Fonts inside form XObjects are not covered and
// keep the foldTeXLigatures fallback.
func texFontFixes(reader *pdf.Reader, page pdf.Dict) map[string]texFontFix {
	var fixes map[string]texFontFix
	for name, fd := range reader.PageFonts(page) {
		if _, has := fd["ToUnicode"]; has {
			continue
		}
		if sub, _ := fd.Name("Subtype"); sub != "Type1" && sub != "MMType1" {
			continue
		}
		base, _ := fd.Name("BaseFont")
		enc := texEncodingFor(string(base))
		if enc == nil {
			continue
		}
		fix := texFontFix{enc: enc, named: map[byte]bool{}}
		switch e := reader.Resolve(fd["Encoding"]).(type) {
		case pdf.Name:
			fix.hasBase = true
		case pdf.Dict:
			_, fix.hasBase = e.Name("BaseEncoding")
			diffs, _ := reader.ResolveArray(e["Differences"])
			var code int
			for _, item := range diffs {
				switch v := item.(type) {
				case int:
					code = v
				case float64:
					code = int(v)
				case pdf.Name:
					if code >= 0 && code < 256 {
						fix.named[byte(code)] = true
					}
					code++
				}
			}
		}
		if fixes == nil {
			fixes = map[string]texFontFix{}
		}
		fixes[string(name)] = fix
	}
	return fixes
}
