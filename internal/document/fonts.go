package document

import (
	"sync"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gobolditalic"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// The Go fonts (BSD license) are built in, so a PDF looks the same on every server. They cover
// Latin, Greek and Cyrillic, but not Asian scripts or emoji.
const (
	sansFamily = "sans"
	monoFamily = "mono"
)

type typeface struct {
	family, style string
	data          []byte
}

var typefaces = []typeface{
	{sansFamily, "", goregular.TTF},
	{sansFamily, "B", gobold.TTF},
	{sansFamily, "I", goitalic.TTF},
	{sansFamily, "BI", gobolditalic.TTF},
	{monoFamily, "", gomono.TTF},
}

func faceOf(r Run) (family, style string) {
	if r.Code {
		return monoFamily, ""
	}
	if r.Bold {
		style = "B"
	}
	if r.Italic {
		style += "I"
	}
	return sansFamily, style
}

// metrics measures text. It keeps the width of each letter it has seen.
type metrics struct {
	font   *sfnt.Font
	buf    sfnt.Buffer
	widths map[rune]float64 // in ems; negative when the font has no such letter
}

var parsedFonts = sync.OnceValues(func() (map[string]*sfnt.Font, error) {
	out := map[string]*sfnt.Font{}
	for _, t := range typefaces {
		f, err := sfnt.Parse(t.data)
		if err != nil {
			return nil, err
		}
		out[t.family+t.style] = f
	}
	return out, nil
})

// fontSet has the metrics of every font, for one document
type fontSet map[string]*metrics

func newFontSet() (fontSet, error) {
	fonts, err := parsedFonts()
	if err != nil {
		return nil, err
	}
	set := fontSet{}
	for name, f := range fonts {
		set[name] = &metrics{font: f, widths: map[rune]float64{}}
	}
	return set, nil
}

func (s fontSet) of(r Run) *metrics {
	family, style := faceOf(r)
	return s[family+style]
}

func (m *metrics) letter(r rune) float64 {
	if w, ok := m.widths[r]; ok {
		return w
	}
	w := -1.0
	// Letters past the basic plane are not in these fonts, and the PDF writer cannot take them.
	if i, err := m.font.GlyphIndex(&m.buf, r); err == nil && i != 0 && r <= 0xFFFF {
		const em = 1000
		if a, err := m.font.GlyphAdvance(&m.buf, i, fixed.I(em), 0); err == nil {
			w = float64(a) / 64 / em
		}
	}
	m.widths[r] = w
	return w
}

// width of text in ems. A letter the font does not have counts as a wide one.
func (m *metrics) width(text string) float64 {
	total := 0.0
	for _, r := range text {
		if w := m.letter(r); w >= 0 {
			total += w
		} else {
			total++
		}
	}
	return total
}
