package pdf

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/responses"
)

// span is a piece of text in one font. y grows upwards, as in PDF.
type span struct {
	text                     string
	left, right, top, bottom float64
	size                     float64
	bold                     bool
}

// segment is a run of spans on one line with no wide gap: a line of prose, or a table cell.
type segment struct {
	spans                    []span
	left, right, top, bottom float64
	size                     float64
}

// row is the segments at the same height, from left to right.
type row struct {
	cells       []segment
	top, bottom float64
}

const (
	// maxColumnDepth allows pages of up to 2^3 text columns.
	maxColumnDepth = 3
	// minColumnLines and minColumnChars tell columns of prose from the columns of a table, whose
	// cells are short.
	minColumnLines = 5
	minColumnChars = 20
	// maxCrossing is the share of segments (titles, full width tables) that may cross the space
	// between two columns.
	maxCrossing = 0.25
)

func (s segment) middle() float64 { return (s.top + s.bottom) / 2 }

func (s segment) text() string {
	var b strings.Builder
	for _, sp := range s.spans {
		b.WriteString(sp.text)
	}
	return strings.TrimSpace(b.String())
}

func (s segment) bold() bool {
	for _, sp := range s.spans {
		if strings.TrimSpace(sp.text) != "" && !sp.bold {
			return false
		}
	}
	return true
}

// spans reads the text of a page with its position and font.
func (d *Document) spans(index int) ([]span, error) {
	if err := d.turnTo(index); err != nil {
		return nil, err
	}
	res, err := d.session.instance.GetPageTextStructured(&requests.GetPageTextStructured{
		Page: d.page(index), Mode: requests.GetPageTextStructuredModeBoth, CollectFontInformation: true,
	})
	if err != nil {
		return nil, fmt.Errorf("read page %d: %w", index+1, err)
	}
	glyphs := toGlyphs(res.Chars)
	out := make([]span, 0, len(res.Rects))
	for _, r := range res.Rects {
		if strings.Contains(strings.TrimSpace(r.Text), " ") {
			pos := r.PointPosition
			r.Text = dropHiddenSpaces(r.Text, inside(glyphs, pos.Left, pos.Right, pos.Top, pos.Bottom))
		}
		if s, ok := toSpan(r); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func toSpan(r *responses.GetPageTextStructuredRect) (span, bool) {
	// A hyphen at the end of a line is kept as its marker, so joining the lines can drop it.
	text := strings.ReplaceAll(r.Text, lineEndHyphen, "\u00ad")
	text = strings.ReplaceAll(cleanText(text), "\n", " ")
	if strings.TrimSpace(text) == "" {
		return span{}, false
	}
	pos := r.PointPosition
	s := span{text: text, left: pos.Left, right: pos.Right, top: pos.Top, bottom: pos.Bottom, size: pos.Top - pos.Bottom}
	if f := r.FontInformation; f != nil {
		if f.RenderedSize > 1 {
			s.size = f.RenderedSize
		}
		name := strings.ToLower(f.Name)
		s.bold = f.Weight >= 600 || strings.Contains(name, "bold") || strings.Contains(name, "black") || strings.Contains(name, "heavy")
	}
	return s, true
}

// segments joins spans that continue each other on a line.
func segments(spans []span) []segment {
	out := make([]segment, 0, len(spans))
	for _, s := range spans {
		if n := len(out); n > 0 && continues(out[n-1], s) {
			extend(&out[n-1], s)
			continue
		}
		out = append(out, segment{spans: []span{s}, left: s.left, right: s.right, top: s.top, bottom: s.bottom, size: s.size})
	}
	return out
}

func continues(seg segment, s span) bool {
	if !sameLine(seg.top, seg.bottom, s.top, s.bottom) {
		return false
	}
	// PDFium splits a line where the font changes or where the text jumps. In one font a gap wider
	// than a space is a jump to the next cell; between fonts it may be a justified space.
	last := seg.spans[len(seg.spans)-1]
	widest := 0.35
	if last.bold != s.bold || last.size != s.size {
		widest = 0.9
	}
	gap := s.left - seg.right
	return gap > -s.size && gap < widest*s.size
}

func extend(seg *segment, s span) {
	last := seg.spans[len(seg.spans)-1]
	if s.left-seg.right > 0.15*s.size && !strings.HasSuffix(last.text, " ") && !strings.HasPrefix(s.text, " ") {
		s.text = " " + s.text
	}
	seg.spans = append(seg.spans, s)
	seg.right = max(seg.right, s.right)
	seg.top = max(seg.top, s.top)
	seg.bottom = min(seg.bottom, s.bottom)
	seg.size = max(seg.size, s.size)
}

// sameLine reports whether two boxes overlap by more than half of the shorter one's height.
func sameLine(topA, bottomA, topB, bottomB float64) bool {
	overlap := min(topA, topB) - max(bottomA, bottomB)
	return overlap > 0.5*min(topA-bottomA, topB-bottomB)
}

// readingOrder splits a page into blocks of rows, in the order a person reads them: columns
// from left to right, broken by titles and tables that run across them.
func readingOrder(segs []segment, depth int) [][]row {
	if len(segs) == 0 {
		return nil
	}
	gutter, ok := findGutter(segs)
	if !ok || depth >= maxColumnDepth {
		return [][]row{rows(segs)}
	}
	var crossing, rest []segment
	for _, s := range segs {
		if s.left < gutter && s.right > gutter {
			crossing = append(crossing, s)
		} else {
			rest = append(rest, s)
		}
	}
	var blocks [][]row
	for _, r := range rows(crossing) {
		var above []segment
		above, rest = splitAbove(rest, (r.top+r.bottom)/2)
		blocks = append(blocks, columns(above, gutter, depth)...)
		blocks = appendRow(blocks, r, len(above) == 0)
	}
	return append(blocks, columns(rest, gutter, depth)...)
}

// appendRow adds r to the last block when nothing came between them, so that a paragraph or a
// table across the page stays together.
func appendRow(blocks [][]row, r row, join bool) [][]row {
	if n := len(blocks); join && n > 0 {
		blocks[n-1] = append(blocks[n-1], r)
		return blocks
	}
	return append(blocks, []row{r})
}

func columns(segs []segment, gutter float64, depth int) [][]row {
	var left, right []segment
	for _, s := range segs {
		if s.right <= gutter {
			left = append(left, s)
		} else {
			right = append(right, s)
		}
	}
	return append(readingOrder(left, depth+1), readingOrder(right, depth+1)...)
}

func splitAbove(segs []segment, y float64) (above, below []segment) {
	for _, s := range segs {
		if s.middle() > y {
			above = append(above, s)
		} else {
			below = append(below, s)
		}
	}
	return above, below
}

// findGutter looks for a vertical line that few segments cross, with prose on both sides.
func findGutter(segs []segment) (float64, bool) {
	if len(segs) < 2*minColumnLines {
		return 0, false
	}
	// Sorted edges give the number of segments on each side of a position without a scan.
	lefts, rights := make([]float64, len(segs)), make([]float64, len(segs))
	for i, s := range segs {
		lefts[i], rights[i] = s.left, s.right
	}
	slices.Sort(lefts)
	slices.Sort(rights)

	best, bestCrossing := 0.0, math.MaxInt
	for i, left := range lefts {
		if i > 0 && left-lefts[i-1] < 0.5 {
			continue
		}
		x := left - 0.5
		onRight := len(lefts) - i
		onLeft, _ := slices.BinarySearch(rights, x)
		crossing := len(segs) - onLeft - onRight
		if onLeft < minColumnLines || onRight < minColumnLines || float64(crossing) > maxCrossing*float64(len(segs)) {
			continue
		}
		if crossing < bestCrossing && proseOnBothSides(segs, x) {
			best, bestCrossing = x, crossing
		}
	}
	return best, bestCrossing < math.MaxInt
}

func proseOnBothSides(segs []segment, x float64) bool {
	var left, right []int
	for _, s := range segs {
		n := utf8.RuneCountInString(s.text())
		switch {
		case s.right <= x:
			left = append(left, n)
		case s.left >= x:
			right = append(right, n)
		}
	}
	return median(left) >= minColumnChars && median(right) >= minColumnChars
}

func median(values []int) int {
	if len(values) == 0 {
		return 0
	}
	slices.Sort(values)
	return values[len(values)/2]
}

// rows groups segments by height, from top to bottom.
func rows(segs []segment) []row {
	sorted := slices.Clone(segs)
	slices.SortStableFunc(sorted, func(a, b segment) int { return cmp.Compare(b.middle(), a.middle()) })
	out := make([]row, 0, len(sorted))
	for _, s := range sorted {
		if n := len(out); n > 0 && sameLine(out[n-1].top, out[n-1].bottom, s.top, s.bottom) {
			r := &out[n-1]
			r.cells = append(r.cells, s)
			continue
		}
		out = append(out, row{cells: []segment{s}, top: s.top, bottom: s.bottom})
	}
	for i := range out {
		out[i].cells = joinCells(out[i].cells)
	}
	return out
}

// joinCells sorts the segments of a row and joins the ones that touch, which happens when the
// file stores the pieces of a line out of order.
func joinCells(cells []segment) []segment {
	slices.SortStableFunc(cells, func(a, b segment) int { return cmp.Compare(a.left, b.left) })
	out := cells[:0:0]
	for _, c := range cells {
		if n := len(out); n > 0 && continues(out[n-1], c.spans[0]) {
			for _, s := range c.spans {
				extend(&out[n-1], s)
			}
			continue
		}
		out = append(out, c)
	}
	return out
}
