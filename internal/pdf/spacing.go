package pdf

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium/responses"
)

// minWordGap is the narrowest space between two words, as a share of the font size. Some programs
// write a space inside a word and move the next letter back over it, so it is in the file but not
// on the page. In the newspapers measured, very few gaps fall between 0.18 and 0.24.
const minWordGap = 0.18

// glyph is one character of a page with its box.
type glyph struct {
	char                     rune
	left, right, top, bottom float64
	size                     float64
}

// toGlyphs keeps the order of chars, which is the one the file stores them in.
func toGlyphs(chars []*responses.GetPageTextStructuredChar) []glyph {
	out := make([]glyph, 0, len(chars))
	for _, c := range chars {
		char, _ := utf8.DecodeRuneInString(c.Text)
		pos := c.PointPosition
		g := glyph{char: char, left: pos.Left, right: pos.Right, top: pos.Top, bottom: pos.Bottom, size: pos.Top - pos.Bottom}
		if f := c.FontInformation; f != nil && f.RenderedSize > 1 {
			g.size = f.RenderedSize
		}
		out = append(out, g)
	}
	return out
}

// dropHiddenSpaces removes from text the spaces that do not show on the page. glyphs are the
// characters of that text. When they do not match it, the text is returned as it is.
func dropHiddenSpaces(text string, glyphs []glyph) string {
	letters := make([]rune, 0, len(glyphs))
	hidden := make(map[int]bool) // by the number of letters before the space
	for i, g := range glyphs {
		if !unicode.IsSpace(g.char) {
			letters = append(letters, g.char)
		} else if g.char == ' ' && i > 0 && i < len(glyphs)-1 && isHidden(glyphs[i-1], glyphs[i+1]) {
			hidden[len(letters)] = true
		}
	}
	if len(hidden) == 0 {
		return text
	}
	var b strings.Builder
	n := 0
	for _, r := range text {
		if r == ' ' && hidden[n] {
			continue
		}
		if !unicode.IsSpace(r) {
			if n >= len(letters) || letters[n] != r {
				return text
			}
			n++
		}
		b.WriteRune(r)
	}
	if n != len(letters) {
		return text
	}
	return b.String()
}

// isHidden reports whether two letters with a space character between them touch on the page.
func isHidden(before, after glyph) bool {
	if !unicode.IsLetter(before.char) || !unicode.IsLetter(after.char) {
		return false
	}
	gap := after.left - before.right
	return sameLine(before.top, before.bottom, after.top, after.bottom) &&
		gap > -before.size && gap < minWordGap*min(before.size, after.size)
}

// inside returns the glyphs whose middle is in the box.
func inside(glyphs []glyph, left, right, top, bottom float64) []glyph {
	var out []glyph
	for _, g := range glyphs {
		x, y := (g.left+g.right)/2, (g.top+g.bottom)/2
		if x >= left && x <= right && y >= bottom && y <= top {
			out = append(out, g)
		}
	}
	return out
}
