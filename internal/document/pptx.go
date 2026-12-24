package document

import (
	"fmt"
	"strings"
)

const (
	slideNS     = `xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` + namespaces
	slideType   = "application/vnd.openxmlformats-officedocument.presentationml."
	slideWidth  = 960.0 // points, 16:9
	slideHeight = 540.0
	slideLeft   = 48.0
	slideTop    = 118.0 // of the body
	slideBody   = 372.0 // height of the body
	slideInner  = slideWidth - 2*slideLeft
	slideLine   = 1.2
	slideGap    = 0.45 // after a paragraph, in font sizes
	minSlide    = 14.0
	maxSlides   = 1000
)

// slideSizes are the font sizes tried for a slide, until its content fits
var slideSizes = []float64{20, 18, 16, minSlide}

// PPTX writes the blocks as a PowerPoint presentation, 16:9. A heading of level 1 or 2, a rule or a
// page break starts a slide. A first slide with only a title and up to two lines is a cover. What
// does not fit in a slide goes on in another one with the same title.
func PPTX(blocks []Block, opts Options) ([]byte, int, error) {
	opts = opts.valid()
	fonts, err := newFontSet()
	if err != nil {
		return nil, 0, err
	}
	w := &pptxWriter{file: newOOXML(), fonts: fonts, opts: opts}
	for i, s := range splitSlides(blocks) {
		if i == 0 && s.isCover() {
			w.cover(s)
			continue
		}
		w.slide(s)
		if w.count > maxSlides {
			return nil, 0, fmt.Errorf("%w: a presentation may have %d slides", ErrTooLong, maxSlides)
		}
	}
	w.frame()
	data, err := w.file.finish("ppt/presentation.xml", titleOf(blocks, opts), opts.Author)
	return data, w.count, err
}

type slide struct {
	title  []Run
	level  int
	blocks []Block
}

func (s slide) isCover() bool {
	if s.level != 1 || len(s.blocks) > 2 {
		return false
	}
	for _, b := range s.blocks {
		if b.Kind != Paragraph {
			return false
		}
	}
	return true
}

func splitSlides(blocks []Block) []slide {
	var out []slide
	current := slide{}
	flush := func() {
		if len(current.title) > 0 || len(current.blocks) > 0 {
			out = append(out, current)
		}
		current = slide{}
	}
	for _, b := range blocks {
		switch {
		case b.Kind == Heading && b.Level <= 2:
			flush()
			current.title, current.level = b.Runs, b.Level
		case b.Kind == Rule || b.Kind == PageBreak:
			flush()
		default:
			current.blocks = append(current.blocks, b)
		}
	}
	flush()
	if len(out) == 0 {
		out = append(out, slide{})
	}
	return out
}

type pptxWriter struct {
	file  *ooxml
	fonts fontSet
	opts  Options
	count int

	shapes strings.Builder // of the slide being written
	rels   relations
	nextID int
}

type box struct{ x, y, w, h float64 }

func (b box) xfrm(tag string) string {
	return fmt.Sprintf(`<%s:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></%s:xfrm>`,
		tag, emu(b.x), emu(b.y), emu(b.w), emu(b.h), tag)
}

func emu(points float64) int { return int(points * emuPerPoint) }

func (w *pptxWriter) begin(layout int) {
	w.shapes.Reset()
	w.rels, w.nextID = relations{}, 1
	w.rels.add("slideLayout", fmt.Sprintf("../slideLayouts/slideLayout%d.xml", layout))
}

func (w *pptxWriter) end() {
	w.count++
	if w.opts.Footer != "" {
		w.shape("Footer", `<p:nvPr/>`, box{slideLeft, 506, slideInner - 60, 20},
			w.paragraph([]Run{{Text: w.opts.Footer}}, 10, `<a:pPr/>`, "6C757D"), "b")
	}
	if w.opts.Numbers {
		w.shape("Slide number", `<p:nvPr/>`, box{slideWidth - slideLeft - 50, 506, 50, 20},
			`<a:p><a:pPr algn="r"/><a:fld id="{B6F15528-21DE-4FAA-801E-634DDDAF4B2B}" type="slidenum"><a:rPr lang="en-US" sz="1000"><a:solidFill><a:srgbClr val="6C757D"/></a:solidFill></a:rPr>`+
				fmt.Sprintf(`<a:t>%d</a:t></a:fld></a:p>`, w.count), "b")
	}
	name := fmt.Sprintf("slide%d.xml", w.count)
	w.file.part("ppt/slides/"+name, slideType+"slide+xml",
		`<p:sld `+slideNS+`><p:cSld>`+shapeTree(w.shapes.String())+`</p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	w.file.write("ppt/slides/_rels/"+name+".rels", []byte(w.rels.xml()))
}

func shapeTree(shapes string) string {
	return `<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>` + shapes + `</p:spTree>`
}

// shape adds a text box. place is its nvPr element, which ties it to a placeholder of the layout.
func (w *pptxWriter) shape(name, place string, b box, paragraphs, anchor string) {
	w.nextID++
	if paragraphs == "" {
		paragraphs = `<a:p/>`
	}
	fmt.Fprintf(&w.shapes, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr txBox="%d"/>%s</p:nvSpPr><p:spPr>%s<a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>`+
		`<p:txBody><a:bodyPr wrap="square" lIns="0" tIns="0" rIns="0" bIns="0" anchor="%s"><a:normAutofit/></a:bodyPr><a:lstStyle/>%s</p:txBody></p:sp>`,
		w.nextID, esc(name), map[bool]int{true: 1, false: 0}[place == `<p:nvPr/>`], place, b.xfrm("a"), anchor, paragraphs)
}

func (w *pptxWriter) cover(s slide) {
	w.begin(1)
	w.shape("Title", `<p:nvPr><p:ph type="ctrTitle"/></p:nvPr>`, box{slideLeft, 150, slideInner, 130}, w.paragraph(bold(s.title), 44, `<a:pPr/>`, "212529"), "b")
	text := ""
	for _, b := range s.blocks {
		text += w.paragraph(b.Runs, 22, `<a:pPr><a:spcAft><a:spcPts val="600"/></a:spcAft></a:pPr>`, "6C757D")
	}
	if text != "" {
		w.shape("Subtitle", `<p:nvPr><p:ph type="subTitle" idx="1"/></p:nvPr>`, box{slideLeft, 300, slideInner, 110}, text, "t")
	}
	w.end()
}

// slide writes a slide, or more than one when the content is long
func (w *pptxWriter) slide(s slide) {
	text, picture := s.beside()
	size, width := slideSizes[0], slideInner
	if picture != nil {
		s.blocks, width = text, slideInner*0.55
	}
	for _, size = range slideSizes {
		if w.height(s.blocks, size, width) <= slideBody {
			break
		}
	}
	for first := true; first || len(s.blocks) > 0; first = false {
		w.begin(2)
		if len(s.title) > 0 {
			w.shape("Title", `<p:nvPr><p:ph type="title"/></p:nvPr>`, box{slideLeft, 36, slideInner, 66},
				w.paragraph(bold(s.title), w.titleSize(s.title), `<a:pPr/>`, "212529"), "b")
		}
		s.blocks = w.body(s.blocks, size, width)
		if first && picture != nil {
			pw, ph := fit(picture.Image, slideInner*0.41, slideBody, 0.75)
			w.picture(picture.Image, box{slideLeft + slideInner - pw, slideTop, pw, ph})
		}
		w.end()
	}
}

// beside returns the text and the picture of a slide that has text and one picture, which go side
// by side.
func (s slide) beside() (text []Block, picture *Block) {
	for i, b := range s.blocks {
		switch {
		case b.Kind == Table || b.Kind == Picture && picture != nil:
			return nil, nil
		case b.Kind == Picture:
			picture = &s.blocks[i]
		default:
			text = append(text, b)
		}
	}
	if len(text) == 0 {
		return nil, nil
	}
	return text, picture
}

func (w *pptxWriter) titleSize(title []Run) float64 {
	for _, size := range []float64{32, 28, 24} {
		if len(w.fonts.wrap(bold(title), size, slideInner)) == 1 {
			return size
		}
	}
	return 22
}

func (w *pptxWriter) height(blocks []Block, size, width float64) float64 {
	total := 0.0
	for _, b := range blocks {
		total += w.blockHeight(b, size, width)
	}
	return total
}

const cellPad = 5.0

func (w *pptxWriter) blockHeight(b Block, size, width float64) float64 {
	switch b.Kind {
	case Table:
		total := size
		for _, h := range w.rowHeights(b, size, width) {
			total += h
		}
		return total
	case Picture:
		_, h := fit(b.Image, width, slideBody, 0.75)
		return h + size*slideGap
	case Code:
		return float64(strings.Count(b.Text, "\n")+1)*size*0.8*slideLine + size*slideGap
	}
	return float64(len(w.fonts.wrap(b.Runs, size, width-indent(b, size))))*size*slideLine + size*slideGap
}

func (w *pptxWriter) rowHeights(b Block, size, width float64) []float64 {
	weights := columnWeights(b.Rows)
	out := make([]float64, len(b.Rows))
	for i, row := range b.Rows {
		lines := 1
		for c, cell := range row {
			lines = max(lines, len(w.fonts.wrap(bold(cell), size*0.8, max(weights[c]*width-2*cellPad, size))))
		}
		out[i] = float64(lines)*size*0.8*slideLine + 2*cellPad
	}
	return out
}

func indent(b Block, size float64) float64 {
	switch b.Kind {
	case ListItem:
		return min(float64(b.Level+1)*size*1.4, slideInner/3)
	case Quote:
		return size
	}
	return 0
}

// body places blocks from the top of the slide and returns the ones that did not fit
func (w *pptxWriter) body(blocks []Block, size, width float64) []Block {
	y, end := slideTop, slideTop+slideBody
	placeholder := `<p:nvPr><p:ph type="body" idx="1"/></p:nvPr>`
	text, textTop := "", y
	flush := func() {
		if text != "" {
			w.shape("Text", placeholder, box{slideLeft, textTop, width, y - textTop}, text, "t")
			placeholder, text = `<p:nvPr/>`, ""
		}
		textTop = y
	}
	for i, b := range blocks {
		h := w.blockHeight(b, size, width)
		if b.Kind == Table {
			flush()
			n, used := w.rowsThatFit(b, size, width, end-y)
			if n < len(b.Rows) && n < 2 && y > slideTop {
				return blocks[i:]
			}
			n = max(n, min(2, len(b.Rows)))
			part := b
			part.Rows = b.Rows[:n]
			w.table(part, size, box{slideLeft, y, width, used})
			if n < len(b.Rows) {
				rest := b
				rest.Rows = append([]Row{b.Rows[0]}, b.Rows[n:]...)
				return append([]Block{rest}, blocks[i+1:]...)
			}
			y += h
			textTop = y
			continue
		}
		if y+h-size*slideGap > end+0.5 && y > slideTop {
			flush()
			return blocks[i:]
		}
		if b.Kind == Picture {
			flush()
			pw, ph := fit(b.Image, width, slideBody, 0.75)
			w.picture(b.Image, box{slideLeft, y, pw, ph})
			y += h
			textTop = y
			continue
		}
		text += w.textBlock(b, size)
		y = min(y+h, end)
	}
	flush()
	return nil
}

func (w *pptxWriter) rowsThatFit(b Block, size, width, room float64) (n int, used float64) {
	for _, h := range w.rowHeights(b, size, width) {
		if used+h > room {
			break
		}
		used += h
		n++
	}
	return n, used
}

func (w *pptxWriter) textBlock(b Block, size float64) string {
	after := fmt.Sprintf(`<a:spcAft><a:spcPts val="%d"/></a:spcAft>`, int(size*slideGap*100))
	left := emu(indent(b, size))
	switch b.Kind {
	case Heading:
		return w.paragraph(bold(b.Runs), size, `<a:pPr>`+after+`<a:buNone/></a:pPr>`, "212529")
	case ListItem:
		bullet, hang := `<a:buNone/>`, 0
		if b.List > 0 {
			hang = -emu(size * 1.1)
			bullet = `<a:buFont typeface="Arial"/><a:buChar char="•"/>`
			if b.Marker != "•" {
				bullet = fmt.Sprintf(`<a:buFont typeface="+mj-lt"/><a:buAutoNum type="arabicPeriod" startAt="%d"/>`, max(1, b.Number))
			}
		}
		return w.paragraph(b.Runs, size, fmt.Sprintf(`<a:pPr marL="%d" indent="%d">%s%s</a:pPr>`, left, hang, after, bullet), "212529")
	case Quote:
		return w.paragraph(b.Runs, size, fmt.Sprintf(`<a:pPr marL="%d">%s<a:buNone/></a:pPr>`, left, after), "6C757D")
	case Code:
		runs := []Run{}
		for i, l := range strings.Split(b.Text, "\n") {
			if i > 0 {
				runs = append(runs, Run{Break: true})
			}
			runs = append(runs, Run{Text: l, Code: true})
		}
		return w.paragraph(runs, size*0.8, `<a:pPr>`+after+`<a:buNone/></a:pPr>`, "212529")
	}
	return w.paragraph(b.Runs, size, `<a:pPr>`+after+`<a:buNone/></a:pPr>`, "212529")
}

func (w *pptxWriter) paragraph(runs []Run, size float64, properties, color string) string {
	var out strings.Builder
	out.WriteString(`<a:p>` + properties)
	for _, r := range runs {
		if r.Break {
			fmt.Fprintf(&out, `<a:br><a:rPr sz="%d"/></a:br>`, int(size*100))
			continue
		}
		attrs := fmt.Sprintf(` lang="en-US" sz="%d"`, int(size*100))
		if r.Bold {
			attrs += ` b="1"`
		}
		if r.Italic {
			attrs += ` i="1"`
		}
		if r.Strike {
			attrs += ` strike="sngStrike"`
		}
		inner := `<a:solidFill><a:srgbClr val="` + color + `"/></a:solidFill>`
		font := "+mn-lt" // the theme's
		if r.Code {
			font = "Consolas"
		}
		inner += `<a:latin typeface="` + font + `"/>`
		if r.Link != "" {
			inner += `<a:hlinkClick r:id="` + w.rels.add("hyperlink", r.Link) + `"/>`
		}
		fmt.Fprintf(&out, `<a:r><a:rPr%s>%s</a:rPr><a:t>%s</a:t></a:r>`, attrs, inner, esc(r.Text))
	}
	out.WriteString(`</a:p>`)
	return out.String()
}

func (w *pptxWriter) table(b Block, size float64, at box) {
	if len(b.Rows) == 0 {
		return
	}
	w.nextID++
	var out strings.Builder
	fmt.Fprintf(&out, `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="Table"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr>%s`+
		`<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr firstRow="1"/><a:tblGrid>`, w.nextID, at.xfrm("p"))
	weights := columnWeights(b.Rows)
	for _, c := range weights {
		fmt.Fprintf(&out, `<a:gridCol w="%d"/>`, emu(c*at.w))
	}
	out.WriteString(`</a:tblGrid>`)
	line := `<a:lnL><a:noFill/></a:lnL><a:lnR><a:noFill/></a:lnR><a:lnT><a:noFill/></a:lnT><a:lnB w="6350"><a:solidFill><a:srgbClr val="CED4DA"/></a:solidFill></a:lnB>`
	for i, h := range w.rowHeights(b, size, at.w) {
		fmt.Fprintf(&out, `<a:tr h="%d">`, emu(h))
		for c := range weights {
			var cell []Run
			if c < len(b.Rows[i]) {
				cell = b.Rows[i][c]
			}
			fill := `<a:noFill/>`
			if i == 0 {
				cell, fill = bold(cell), `<a:solidFill><a:srgbClr val="F1F3F5"/></a:solidFill>`
			}
			align := "l"
			if c < len(b.Align) {
				align = map[Align]string{Left: "l", Center: "ctr", Right: "r"}[b.Align[c]]
			}
			pad := emu(cellPad)
			fmt.Fprintf(&out, `<a:tc><a:txBody><a:bodyPr/><a:lstStyle/>%s</a:txBody><a:tcPr marL="%d" marR="%d" marT="%d" marB="%d">%s%s</a:tcPr></a:tc>`,
				w.paragraph(cell, size*0.8, `<a:pPr algn="`+align+`"/>`, "212529"), pad, pad, pad, pad, line, fill)
		}
		out.WriteString(`</a:tr>`)
	}
	out.WriteString(`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`)
	w.shapes.WriteString(out.String())
}

func (w *pptxWriter) picture(img *Image, at box) {
	w.nextID++
	id := w.rels.add("image", "../media/"+w.file.picture("ppt", img))
	fmt.Fprintf(&w.shapes, `<p:pic><p:nvPicPr><p:cNvPr id="%d" name="%s" descr="%s"/><p:cNvPicPr><a:picLocks noChangeAspect="1"/></p:cNvPicPr><p:nvPr/></p:nvPicPr>`+
		`<p:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></p:blipFill><p:spPr>%s<a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr></p:pic>`,
		w.nextID, esc(img.Name), esc(img.Alt), id, at.xfrm("a"))
}

// frame writes the presentation, its master, two layouts and the theme
func (w *pptxWriter) frame() {
	var rels relations
	master := rels.add("slideMaster", "slideMasters/slideMaster1.xml")
	var ids strings.Builder
	for i := range w.count {
		fmt.Fprintf(&ids, `<p:sldId id="%d" r:id="%s"/>`, 256+i, rels.add("slide", fmt.Sprintf("slides/slide%d.xml", i+1)))
	}
	rels.add("theme", "theme/theme1.xml")
	w.file.part("ppt/presentation.xml", slideType+"presentation.main+xml", fmt.Sprintf(
		`<p:presentation %s><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="%s"/></p:sldMasterIdLst><p:sldIdLst>%s</p:sldIdLst>`+
			`<p:sldSz cx="%d" cy="%d"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`,
		slideNS, master, ids.String(), emu(slideWidth), emu(slideHeight)))
	w.file.write("ppt/_rels/presentation.xml.rels", []byte(rels.xml()))

	place := func(id int, name, kind string, b box, size int, anchor string) string {
		return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph %s/></p:nvPr></p:nvSpPr><p:spPr>%s<a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>`+
			`<p:txBody><a:bodyPr lIns="0" tIns="0" rIns="0" bIns="0" anchor="%s"><a:normAutofit/></a:bodyPr><a:lstStyle><a:lvl1pPr marL="0" indent="0"><a:buNone/><a:defRPr sz="%d"/></a:lvl1pPr></a:lstStyle><a:p><a:r><a:rPr lang="en-US"/><a:t>%s</a:t></a:r></a:p></p:txBody></p:sp>`,
			id, name, kind, b.xfrm("a"), anchor, size*100, name)
	}
	title := place(2, "Title", `type="title"`, box{slideLeft, 36, slideInner, 66}, 32, "b")
	body := place(3, "Text", `type="body" idx="1"`, box{slideLeft, slideTop, slideInner, slideBody}, 20, "t")
	cover := place(2, "Title", `type="ctrTitle"`, box{slideLeft, 150, slideInner, 130}, 44, "b") +
		place(3, "Subtitle", `type="subTitle" idx="1"`, box{slideLeft, 300, slideInner, 110}, 22, "t")

	var masterRels relations
	layouts := ""
	for i, l := range []struct{ name, kind, shapes string }{{"Cover", "title", cover}, {"Title and text", "obj", title + body}} {
		file := fmt.Sprintf("slideLayout%d.xml", i+1)
		w.file.part("ppt/slideLayouts/"+file, slideType+"slideLayout+xml", fmt.Sprintf(
			`<p:sldLayout %s type="%s"><p:cSld name="%s">%s</p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`,
			slideNS, l.kind, l.name, shapeTree(l.shapes)))
		var layoutRels relations
		layoutRels.add("slideMaster", "../slideMasters/slideMaster1.xml")
		w.file.write("ppt/slideLayouts/_rels/"+file+".rels", []byte(layoutRels.xml()))
		layouts += fmt.Sprintf(`<p:sldLayoutId id="%d" r:id="%s"/>`, 2147483649+i, masterRels.add("slideLayout", "../slideLayouts/"+file))
	}
	masterRels.add("theme", "../theme/theme1.xml")
	w.file.part("ppt/slideMasters/slideMaster1.xml", slideType+"slideMaster+xml",
		`<p:sldMaster `+slideNS+`><p:cSld><p:bg><p:bgPr><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill><a:effectLst/></p:bgPr></p:bg>`+shapeTree(title+body)+`</p:cSld>`+
			`<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>`+
			`<p:sldLayoutIdLst>`+layouts+`</p:sldLayoutIdLst><p:txStyles><p:titleStyle><a:lvl1pPr><a:defRPr sz="3200" b="1"/></a:lvl1pPr></p:titleStyle>`+
			`<p:bodyStyle><a:lvl1pPr><a:defRPr sz="2000"/></a:lvl1pPr></p:bodyStyle><p:otherStyle/></p:txStyles></p:sldMaster>`)
	w.file.write("ppt/slideMasters/_rels/slideMaster1.xml.rels", []byte(masterRels.xml()))
	w.file.part("ppt/theme/theme1.xml", "application/vnd.openxmlformats-officedocument.theme+xml", officeTheme())
}

func officeTheme() string {
	colors := ""
	for _, c := range [][2]string{
		{"dk1", "212529"}, {"lt1", "FFFFFF"}, {"dk2", "343A40"}, {"lt2", "F1F3F5"}, {"accent1", "0B57D0"}, {"accent2", "1E8E3E"},
		{"accent3", "F29900"}, {"accent4", "C5221F"}, {"accent5", "8430CE"}, {"accent6", "12868F"}, {"hlink", "0B57D0"}, {"folHlink", "8430CE"},
	} {
		colors += fmt.Sprintf(`<a:%s><a:srgbClr val="%s"/></a:%s>`, c[0], c[1], c[0])
	}
	font := `<a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/>`
	fill := strings.Repeat(`<a:solidFill><a:schemeClr val="phClr"/></a:solidFill>`, 3)
	line := strings.Repeat(`<a:ln w="6350"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln>`, 3)
	effect := strings.Repeat(`<a:effectStyle><a:effectLst/></a:effectStyle>`, 3)
	return `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Fuse"><a:themeElements><a:clrScheme name="Fuse">` + colors +
		`</a:clrScheme><a:fontScheme name="Fuse"><a:majorFont>` + font + `</a:majorFont><a:minorFont>` + font + `</a:minorFont></a:fontScheme>` +
		`<a:fmtScheme name="Fuse"><a:fillStyleLst>` + fill + `</a:fillStyleLst><a:lnStyleLst>` + line + `</a:lnStyleLst><a:effectStyleLst>` + effect +
		`</a:effectStyleLst><a:bgFillStyleLst>` + fill + `</a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`
}
