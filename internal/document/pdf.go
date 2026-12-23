package document

import (
	"bytes"
	"cmp"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"maps"
	"slices"
	"strings"

	"codeberg.org/go-pdf/fpdf"
)

const (
	pointMM      = 25.4 / 72
	pdfMargin    = 20.0 // millimeters
	pdfBodySize  = 10.5 // points
	pdfTableSize = 9.5
	pdfCodeSize  = 9.0
	pdfLine      = 1.4 // line height, in font sizes
	pdfIndent    = 6.0 // of each list level
	pdfCellPad   = 1.6
	pixelMM      = 25.4 / 96
)

var pdfHeadingSizes = [...]float64{20, 15, 12.5, 11, 10.5, 10.5}

type rgb struct{ r, g, b int }

var (
	inkColor   = rgb{33, 37, 41}
	mutedColor = rgb{108, 117, 125}
	linkColor  = rgb{11, 87, 208}
	ruleColor  = rgb{206, 212, 218}
	fillColor  = rgb{241, 243, 245}
)

// PDF writes the blocks as a PDF. missing has the letters that the built-in fonts do not have,
// which are written as "?".
func PDF(blocks []Block, opts Options) (data []byte, missing string, err error) {
	opts = opts.valid()
	width, height, err := opts.page()
	if err != nil {
		return nil, "", err
	}
	fonts, err := newFontSet()
	if err != nil {
		return nil, "", err
	}
	w := &pdfWriter{
		f:       fpdf.NewCustom(&fpdf.InitType{OrientationStr: "P", UnitStr: "mm", Size: fpdf.SizeType{Wd: width, Ht: height}}),
		fonts:   fonts,
		width:   width - 2*pdfMargin,
		bottom:  height - pdfMargin,
		missing: map[rune]bool{},
		images:  map[string]bool{},
	}
	for _, t := range typefaces {
		w.f.AddUTF8FontFromBytes(t.family, t.style, t.data)
	}
	w.f.SetTitle(titleOf(blocks, opts), true)
	w.f.SetAuthor(opts.Author, true)
	w.f.SetCreator("Fuse", true)
	w.f.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	w.f.SetAutoPageBreak(false, 0)
	w.f.SetHeaderFunc(func() { w.margins(opts, height) })
	w.f.AddPage()
	for i, b := range blocks {
		if err := w.block(b, i+1 < len(blocks)); err != nil {
			return nil, "", err
		}
	}
	var buf bytes.Buffer
	if err := w.f.Output(&buf); err != nil {
		return nil, "", fmt.Errorf("write the PDF: %w", err)
	}
	return buf.Bytes(), string(slices.Sorted(maps.Keys(w.missing))), nil
}

type pdfWriter struct {
	f       *fpdf.Fpdf
	fonts   fontSet
	width   float64 // of the text
	bottom  float64 // where the text ends
	missing map[rune]bool
	images  map[string]bool
}

// margins writes the header and the footer of a page
func (w *pdfWriter) margins(opts Options, height float64) {
	const size = 8.0
	put := func(text string, y float64, align Align) {
		if text == "" {
			return
		}
		lines := w.fonts.wrap([]Run{{Text: text}}, size*pointMM, w.width)
		w.line(lines[0], pdfMargin, y, w.width, size, align, mutedColor)
	}
	put(opts.Header, pdfMargin/2, Left)
	put(opts.Footer, height-pdfMargin/2-size*pointMM, Left)
	if opts.Numbers {
		put(fmt.Sprint(w.f.PageNo()), height-pdfMargin/2-size*pointMM, Right)
	}
	w.f.SetXY(pdfMargin, pdfMargin)
}

// room starts a new page when h does not fit in this one
func (w *pdfWriter) room(h float64) {
	if y := w.f.GetY(); y+h > w.bottom && y > pdfMargin {
		w.f.AddPage()
	}
}

func (w *pdfWriter) space(mm float64) {
	if y := w.f.GetY(); y > pdfMargin {
		w.f.SetY(y + mm)
	}
}

func (w *pdfWriter) block(b Block, more bool) error {
	switch b.Kind {
	case Paragraph:
		w.text(b.Runs, pdfMargin, pdfBodySize, inkColor)
		w.space(2.5)
	case Heading:
		w.heading(b, more)
	case ListItem:
		w.listItem(b)
	case Quote:
		w.quote(b)
	case Code:
		w.code(b)
	case Table:
		w.table(b)
	case Picture:
		return w.picture(b.Image)
	case Rule:
		w.space(2)
		w.room(2)
		y := w.f.GetY()
		w.stroke(pdfMargin, y, pdfMargin+w.width, y)
		w.f.SetY(y + 4)
	case PageBreak:
		w.f.AddPage()
	}
	return nil
}

func (w *pdfWriter) stroke(x1, y1, x2, y2 float64) {
	w.f.SetDrawColor(ruleColor.r, ruleColor.g, ruleColor.b)
	w.f.SetLineWidth(0.25)
	w.f.Line(x1, y1, x2, y2)
}

func (w *pdfWriter) fill(x, y, width, height float64) {
	w.f.SetFillColor(fillColor.r, fillColor.g, fillColor.b)
	w.f.Rect(x, y, width, height, "F")
}

// text writes runs from x to the right margin, over as many pages as it takes
func (w *pdfWriter) text(runs []Run, x, size float64, color rgb) {
	width := pdfMargin + w.width - x
	height := size * pointMM * pdfLine
	for _, l := range w.fonts.wrap(runs, size*pointMM, width) {
		w.room(height)
		y := w.f.GetY()
		w.line(l, x, y, width, size, Left, color)
		w.f.SetY(y + height)
	}
}

func (w *pdfWriter) heading(b Block, more bool) {
	size := pdfHeadingSizes[b.Level-1]
	w.space(size * 0.25)
	keep := size * pointMM * pdfLine
	if more {
		keep += 3 * pdfBodySize * pointMM * pdfLine // a heading does not stay alone at the end of a page
	}
	w.room(keep)
	w.f.Bookmark(w.known(plain(b.Runs), w.fonts[sansFamily]), b.Level-1, -1)
	w.text(bold(b.Runs), pdfMargin, size, inkColor)
	w.space(size * 0.12)
}

func bold(runs []Run) []Run {
	out := slices.Clone(runs)
	for i := range out {
		out[i].Bold = true
	}
	return out
}

func (w *pdfWriter) listItem(b Block) {
	x := pdfMargin + min(float64(b.Level+1)*pdfIndent, w.width/2)
	height := pdfBodySize * pointMM * pdfLine
	w.room(height)
	if b.Marker != "" {
		marker := w.fonts.wrap([]Run{{Text: b.Marker}}, pdfBodySize*pointMM, w.width)[0]
		w.line(marker, x-marker.width()-1.8, w.f.GetY(), marker.width(), pdfBodySize, Left, inkColor)
	}
	w.text(b.Runs, x, pdfBodySize, inkColor)
	w.space(1)
}

func (w *pdfWriter) quote(b Block) {
	size := pdfBodySize * pointMM
	height := size * pdfLine
	for _, l := range w.fonts.wrap(b.Runs, size, w.width-5) {
		w.room(height)
		y := w.f.GetY()
		w.f.SetFillColor(ruleColor.r, ruleColor.g, ruleColor.b)
		w.f.Rect(pdfMargin, y, 0.8, height, "F")
		w.line(l, pdfMargin+5, y, w.width-5, pdfBodySize, Left, mutedColor)
		w.f.SetY(y + height)
	}
	w.space(2.5)
}

func (w *pdfWriter) code(b Block) {
	height := pdfCodeSize * pointMM * pdfLine
	for _, text := range strings.Split(strings.ReplaceAll(b.Text, "\t", "    "), "\n") {
		// Spaces matter in code, so they are kept as letters.
		runs := []Run{{Text: strings.ReplaceAll(text, " ", "\u00a0"), Code: true}}
		for _, l := range w.fonts.wrap(runs, pdfCodeSize*pointMM, w.width-6) {
			w.room(height)
			y := w.f.GetY()
			w.fill(pdfMargin, y, w.width, height+0.1)
			w.line(l, pdfMargin+3, y, w.width-6, pdfCodeSize, Left, inkColor)
			w.f.SetY(y + height)
		}
	}
	w.space(3)
}

// line writes one line of text at x and y
func (w *pdfWriter) line(l line, x, y, width, size float64, align Align, color rgb) {
	switch align {
	case Center:
		x += (width - l.width()) / 2
	case Right:
		x += width - l.width()
	case Left:
	}
	height := size * pointMM * pdfLine
	for i := 0; i < len(l); {
		// Words with the same format are written together.
		end, text, total := i, "", 0.0
		for ; end < len(l) && sameFormat(l[i].Run, l[end].Run); end++ {
			text += l[end].Text
			total += l[end].width
		}
		run := l[i].Run
		family, style := faceOf(run)
		c := color
		if run.Link != "" {
			c = linkColor
		}
		if run.Strike {
			style += "S"
		}
		w.f.SetFont(family, style, size)
		w.f.SetTextColor(c.r, c.g, c.b)
		w.f.SetXY(x, y)
		w.f.CellFormat(total, height, w.known(text, w.fonts.of(run)), "", 0, "L", false, 0, run.Link)
		x += total
		i = end
	}
}

func sameFormat(a, b Run) bool {
	a.Text, b.Text = "", ""
	return a == b
}

// known replaces the letters the font does not have
func (w *pdfWriter) known(text string, m *metrics) string {
	return strings.Map(func(r rune) rune {
		if m.letter(r) >= 0 {
			return r
		}
		w.missing[r] = true
		return '?'
	}, text)
}

func (w *pdfWriter) table(b Block) {
	if len(b.Rows) == 0 {
		return
	}
	widths := columnWeights(b.Rows)
	for i := range widths {
		widths[i] *= w.width
	}
	w.space(1)
	header := w.wrapRow(bolder(b.Rows[0]), widths)
	w.room(2 * header.height())
	w.row(header, widths, b.Align, true, nil)
	for _, r := range b.Rows[1:] {
		w.row(w.wrapRow(r, widths), widths, b.Align, false, &header)
	}
	w.space(4)
}

func bolder(r Row) Row {
	out := make(Row, len(r))
	for i, cell := range r {
		out[i] = bold(cell)
	}
	return out
}

// pdfRow is a table row with its text broken into lines
type pdfRow struct{ cells [][]line }

func (r pdfRow) lines() int {
	n := 1
	for _, c := range r.cells {
		n = max(n, len(c))
	}
	return n
}

const tableLine = pdfTableSize * pointMM * pdfLine

func (r pdfRow) height() float64 { return float64(r.lines())*tableLine + 2*pdfCellPad }

func (w *pdfWriter) wrapRow(r Row, widths []float64) pdfRow {
	out := pdfRow{cells: make([][]line, len(r))}
	for i, cell := range r {
		out.cells[i] = w.fonts.wrap(cell, pdfTableSize*pointMM, max(widths[i]-2*pdfCellPad, pdfTableSize*pointMM))
	}
	return out
}

// row writes a table row. One that does not fit goes to the next page, under the header again. One
// that is taller than a page is split.
func (w *pdfWriter) row(r pdfRow, widths []float64, align []Align, head bool, header *pdfRow) {
	newPage := func() {
		w.f.AddPage()
		if header != nil && header.height() < (w.bottom-pdfMargin)/3 {
			w.row(*header, widths, align, true, nil)
		}
	}
	if w.f.GetY()+r.height() > w.bottom && w.f.GetY() > pdfMargin && r.height() < (w.bottom-pdfMargin)*2/3 {
		newPage()
	}
	for {
		y := w.f.GetY()
		fit := int((w.bottom - y - 2*pdfCellPad) / tableLine)
		if fit < 1 {
			if y <= pdfMargin {
				fit = 1
			} else {
				newPage()
				y = w.f.GetY()
				fit = max(1, int((w.bottom-y-2*pdfCellPad)/tableLine))
			}
		}
		part, rest := r.cut(fit)
		if head {
			w.fill(pdfMargin, y, w.width, part.height())
		}
		x := pdfMargin
		for i, cell := range part.cells {
			a := Left
			if i < len(align) {
				a = align[i]
			}
			for k, l := range cell {
				w.line(l, x+pdfCellPad, y+pdfCellPad+float64(k)*tableLine, widths[i]-2*pdfCellPad, pdfTableSize, a, inkColor)
			}
			x += widths[i]
		}
		y += part.height()
		w.stroke(pdfMargin, y, pdfMargin+w.width, y)
		w.f.SetXY(pdfMargin, y)
		if rest == nil {
			return
		}
		r = *rest
		newPage()
	}
}

func (r pdfRow) cut(lines int) (part pdfRow, rest *pdfRow) {
	if r.lines() <= lines {
		return r, nil
	}
	rest = &pdfRow{cells: make([][]line, len(r.cells))}
	part.cells = make([][]line, len(r.cells))
	for i, c := range r.cells {
		n := min(lines, len(c))
		part.cells[i], rest.cells[i] = c[:n], c[n:]
	}
	return part, rest
}

func (w *pdfWriter) picture(img *Image) error {
	width, height := fit(img, w.width, (w.bottom-pdfMargin)*0.7, pixelMM)
	w.space(1)
	w.room(height)
	name := fmt.Sprintf("%p", &img.Data[0])
	opts := fpdf.ImageOptions{ImageType: img.Format}
	if !w.images[name] {
		data := img.Data
		if img.Format == "png" {
			// fpdf does not read every kind of PNG, such as interlaced ones.
			var err error
			if data, err = simplePNG(data); err != nil {
				return err
			}
		}
		w.f.RegisterImageOptionsReader(name, opts, bytes.NewReader(data))
		if w.f.Err() {
			return fmt.Errorf("picture %s: %w", img.Name, cmp.Or(w.f.Error(), ErrBadImage))
		}
		w.images[name] = true
	}
	y := w.f.GetY()
	w.f.ImageOptions(name, pdfMargin, y, width, height, false, opts, 0, "")
	w.f.SetY(y + height + 3)
	return nil
}

// fit returns the size of a picture that fits in a box, keeping its shape
func fit(img *Image, maxWidth, maxHeight, pixel float64) (width, height float64) {
	width, height = float64(img.Width)*pixel, float64(img.Height)*pixel
	scale := min(1, maxWidth/width, maxHeight/height)
	return width * scale, height * scale
}

func simplePNG(data []byte) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrBadImage
	}
	dst := image.NewNRGBA(image.Rect(0, 0, src.Bounds().Dx(), src.Bounds().Dy()))
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
