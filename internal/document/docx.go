package document

import (
	"fmt"
	"math"
	"strings"
)

const (
	wordNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" ` +
		`xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" ` + namespaces
	wordType     = "application/vnd.openxmlformats-officedocument.wordprocessingml."
	docxMargin   = 25.0 // millimeters
	bulletListID = 1
)

// DOCX writes the blocks as a Word document. Headings, lists and tables use Word's own styles, so
// the look can be changed in Word in one place.
func DOCX(blocks []Block, opts Options) ([]byte, error) {
	opts = opts.valid()
	width, height, err := opts.page()
	if err != nil {
		return nil, err
	}
	w := &docxWriter{file: newOOXML(), width: width - 2*docxMargin, height: height - 2*docxMargin, numbered: map[int]int{}}
	w.rels.add("styles", "styles.xml")
	w.rels.add("numbering", "numbering.xml")
	for _, b := range blocks {
		w.block(b)
	}
	section := w.margins(opts)
	orient := ""
	if opts.Landscape {
		orient = ` w:orient="landscape"`
	}
	margin := twips(docxMargin)
	w.file.part("word/document.xml", wordType+"document.main+xml", fmt.Sprintf(
		`<w:document %s><w:body>%s<w:sectPr>%s<w:pgSz w:w="%d" w:h="%d"%s/>`+
			`<w:pgMar w:top="%d" w:right="%d" w:bottom="%d" w:left="%d" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr></w:body></w:document>`,
		wordNS, w.body.String(), section, twips(width), twips(height), orient, margin, margin, margin, margin))
	w.file.part("word/styles.xml", wordType+"styles+xml", docxStyles())
	w.file.part("word/numbering.xml", wordType+"numbering+xml", w.numbering())
	w.file.write("word/_rels/document.xml.rels", []byte(w.rels.xml()))
	return w.file.finish("word/document.xml", titleOf(blocks, opts), opts.Author)
}

func twips(mm float64) int { return int(math.Round(mm * twipsPerMM)) }

type docxWriter struct {
	file          *ooxml
	body          strings.Builder
	rels          relations
	width, height float64
	drawings      int
	numbered      map[int]int // Word's list id for each numbered list
	starts        []int       // first number of each numbered list
}

// margins adds the header and the footer, and returns the links to them
func (w *docxWriter) margins(opts Options) string {
	var out strings.Builder
	add := func(kind, content string) {
		name := kind + "1.xml"
		tag := map[string]string{"header": "hdr", "footer": "ftr"}[kind]
		w.file.part("word/"+name, wordType+kind+"+xml", fmt.Sprintf(`<w:%s %s><w:p>%s</w:p></w:%s>`, tag, wordNS, content, tag))
		fmt.Fprintf(&out, `<w:%sReference w:type="default" r:id="%s"/>`, kind, w.rels.add(kind, name))
	}
	if opts.Header != "" {
		add("header", `<w:pPr><w:pStyle w:val="Header"/></w:pPr>`+docxText(opts.Header, ""))
	}
	if opts.Footer != "" || opts.Numbers {
		content := fmt.Sprintf(`<w:pPr><w:pStyle w:val="Footer"/><w:tabs><w:tab w:val="right" w:pos="%d"/></w:tabs></w:pPr>`, twips(w.width))
		content += docxText(opts.Footer, "")
		if opts.Numbers {
			content += `<w:r><w:tab/></w:r><w:fldSimple w:instr=" PAGE "><w:r><w:t>1</w:t></w:r></w:fldSimple>`
		}
		add("footer", content)
	}
	return out.String()
}

func (w *docxWriter) block(b Block) {
	switch b.Kind {
	case Paragraph:
		w.paragraph("", w.runs(b.Runs, ""))
	case Heading:
		w.paragraph(fmt.Sprintf(`<w:pStyle w:val="Heading%d"/>`, b.Level), w.runs(b.Runs, ""))
	case ListItem:
		w.listItem(b)
	case Quote:
		w.paragraph(`<w:pStyle w:val="Quote"/>`, w.runs(b.Runs, ""))
	case Code:
		lines := strings.Split(b.Text, "\n")
		for i := range lines {
			lines[i] = docxText(lines[i], "")
		}
		w.paragraph(`<w:pStyle w:val="Code"/>`, strings.Join(lines, `<w:r><w:br/></w:r>`))
	case Table:
		w.table(b)
	case Picture:
		w.paragraph("", w.picture(b.Image))
	case Rule:
		w.paragraph(`<w:pBdr><w:bottom w:val="single" w:sz="6" w:space="1" w:color="CED4DA"/></w:pBdr>`, "")
	case PageBreak:
		w.paragraph("", `<w:r><w:br w:type="page"/></w:r>`)
	}
}

func (w *docxWriter) paragraph(properties, content string) {
	w.body.WriteString(`<w:p>`)
	if properties != "" {
		w.body.WriteString(`<w:pPr>` + properties + `</w:pPr>`)
	}
	w.body.WriteString(content + `</w:p>`)
}

func (w *docxWriter) listItem(b Block) {
	level := min(b.Level, 8)
	if b.List == 0 { // more text of the item above
		w.paragraph(fmt.Sprintf(`<w:pStyle w:val="ListParagraph"/><w:ind w:left="%d"/>`, 720+360*level), w.runs(b.Runs, ""))
		return
	}
	id := bulletListID
	if b.Marker != "•" {
		if w.numbered[b.List] == 0 {
			w.starts = append(w.starts, b.Number)
			w.numbered[b.List] = bulletListID + len(w.starts)
		}
		id = w.numbered[b.List]
	}
	w.paragraph(fmt.Sprintf(`<w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr>`, level, id),
		w.runs(b.Runs, ""))
}

// runs writes text with its format. extra goes in the properties of every run.
func (w *docxWriter) runs(runs []Run, extra string) string {
	var out strings.Builder
	for _, r := range runs {
		if r.Break {
			out.WriteString(`<w:r><w:br/></w:r>`)
			continue
		}
		// The schema wants the properties in this order.
		p := ""
		if r.Link != "" {
			p += `<w:rStyle w:val="Hyperlink"/>`
		}
		if r.Code {
			p += `<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/>`
		}
		if r.Bold {
			p += `<w:b/>`
		} else {
			p += extra
		}
		if r.Italic {
			p += `<w:i/>`
		}
		if r.Strike {
			p += `<w:strike/>`
		}
		text := docxText(r.Text, p)
		if r.Link != "" {
			text = fmt.Sprintf(`<w:hyperlink r:id="%s">%s</w:hyperlink>`, w.rels.add("hyperlink", r.Link), text)
		}
		out.WriteString(text)
	}
	return out.String()
}

func docxText(text, properties string) string {
	if text == "" {
		return ""
	}
	if properties != "" {
		properties = `<w:rPr>` + properties + `</w:rPr>`
	}
	return `<w:r>` + properties + `<w:t xml:space="preserve">` + esc(text) + `</w:t></w:r>`
}

func (w *docxWriter) table(b Block) {
	columns := columnsOf(b.Rows)
	if columns == 0 {
		return
	}
	weights := columnWeights(b.Rows)
	total := twips(w.width)
	fmt.Fprintf(&w.body, `<w:tbl><w:tblPr><w:tblStyle w:val="TableGrid"/><w:tblW w:w="%d" w:type="dxa"/><w:tblLayout w:type="fixed"/></w:tblPr><w:tblGrid>`, total)
	widths := make([]int, columns)
	for i := range widths {
		widths[i] = int(weights[i] * float64(total))
		fmt.Fprintf(&w.body, `<w:gridCol w:w="%d"/>`, widths[i])
	}
	w.body.WriteString(`</w:tblGrid>`)
	for i, row := range b.Rows {
		w.body.WriteString(`<w:tr><w:trPr><w:cantSplit/>`)
		if i == 0 {
			w.body.WriteString(`<w:tblHeader/>`)
		}
		w.body.WriteString(`</w:trPr>`)
		for c := range columns {
			shade, weight := "", ""
			if i == 0 {
				shade, weight = `<w:shd w:val="clear" w:color="auto" w:fill="F1F3F5"/>`, `<w:b/>`
			}
			content := ""
			if c < len(row) {
				content = w.runs(row[c], weight)
			}
			align := ""
			if c < len(b.Align) && b.Align[c] != Left {
				align = fmt.Sprintf(`<w:jc w:val="%s"/>`, map[Align]string{Center: "center", Right: "right"}[b.Align[c]])
			}
			fmt.Fprintf(&w.body, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>%s</w:tcPr><w:p><w:pPr><w:pStyle w:val="TableText"/>%s</w:pPr>%s</w:p></w:tc>`,
				widths[c], shade, align, content)
		}
		w.body.WriteString(`</w:tr>`)
	}
	w.body.WriteString(`</w:tbl>`)
	w.paragraph("", "") // Word joins two tables that have nothing between them
}

func (w *docxWriter) picture(img *Image) string {
	w.drawings++
	width, height := fit(img, w.width*emuPerMM, w.height*0.7*emuPerMM, emuPerPixel)
	id := w.rels.add("image", "media/"+w.file.picture("word", img))
	return fmt.Sprintf(`<w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0"><wp:extent cx="%d" cy="%d"/>`+
		`<wp:docPr id="%d" name="Picture %d" descr="%s"/>`+
		`<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture">`+
		`<pic:pic xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:nvPicPr><pic:cNvPr id="%d" name="%s"/><pic:cNvPicPr/></pic:nvPicPr>`+
		`<pic:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill>`+
		`<pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr>`+
		`</pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`,
		int(width), int(height), w.drawings, w.drawings, esc(img.Alt), w.drawings, esc(img.Name), id, int(width), int(height))
}

func (w *docxWriter) numbering() string {
	var out strings.Builder
	out.WriteString(`<w:numbering ` + wordNS + `>`)
	for id, numbered := range []bool{false, true} {
		fmt.Fprintf(&out, `<w:abstractNum w:abstractNumId="%d"><w:multiLevelType w:val="hybridMultilevel"/>`, id)
		for level := range 9 {
			format, text := "bullet", []string{"•", "◦", "▪"}[level%3]
			if numbered {
				format, text = "decimal", fmt.Sprintf("%%%d.", level+1)
			}
			fmt.Fprintf(&out, `<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/>`+
				`<w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`, level, format, text, 720+360*level)
		}
		out.WriteString(`</w:abstractNum>`)
	}
	fmt.Fprintf(&out, `<w:num w:numId="%d"><w:abstractNumId w:val="0"/></w:num>`, bulletListID)
	for i, start := range w.starts {
		fmt.Fprintf(&out, `<w:num w:numId="%d"><w:abstractNumId w:val="1"/>`, bulletListID+1+i)
		for level := range 9 {
			fmt.Fprintf(&out, `<w:lvlOverride w:ilvl="%d"><w:startOverride w:val="%d"/></w:lvlOverride>`, level, start)
		}
		out.WriteString(`</w:num>`)
	}
	out.WriteString(`</w:numbering>`)
	return out.String()
}

func docxStyles() string {
	var out strings.Builder
	out.WriteString(`<w:styles ` + wordNS + `><w:docDefaults><w:rPrDefault><w:rPr>` +
		`<w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:eastAsia="Calibri" w:cs="Calibri"/><w:sz w:val="22"/><w:szCs w:val="22"/></w:rPr></w:rPrDefault>` +
		`<w:pPrDefault><w:pPr><w:spacing w:after="140" w:line="269" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:qFormat/></w:style>`)
	style := func(id, name, paragraph, run string) {
		fmt.Fprintf(&out, `<w:style w:type="paragraph" w:styleId="%s"><w:name w:val="%s"/><w:basedOn w:val="Normal"/><w:qFormat/><w:pPr>%s</w:pPr><w:rPr>%s</w:rPr></w:style>`,
			id, name, paragraph, run)
	}
	for i, size := range []int{40, 30, 26, 23, 22, 22} {
		style(fmt.Sprintf("Heading%d", i+1), fmt.Sprintf("heading %d", i+1),
			fmt.Sprintf(`<w:keepNext/><w:keepLines/><w:spacing w:before="%d" w:after="100"/><w:outlineLvl w:val="%d"/>`, size*8, i),
			fmt.Sprintf(`<w:b/><w:color w:val="212529"/><w:sz w:val="%d"/><w:szCs w:val="%d"/>`, size, size))
	}
	style("ListParagraph", "List Paragraph", `<w:spacing w:after="60"/><w:ind w:left="720"/>`, "")
	style("Quote", "Quote", `<w:pBdr><w:left w:val="single" w:sz="18" w:space="10" w:color="CED4DA"/></w:pBdr><w:ind w:left="284"/>`, `<w:color w:val="6C757D"/>`)
	style("Code", "Code", `<w:shd w:val="clear" w:color="auto" w:fill="F1F3F5"/><w:spacing w:line="240" w:lineRule="auto"/>`,
		`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="19"/>`)
	style("TableText", "Table Text", `<w:spacing w:before="40" w:after="40" w:line="240" w:lineRule="auto"/>`, `<w:sz w:val="20"/>`)
	style("Header", "header", "", `<w:color w:val="6C757D"/><w:sz w:val="18"/>`)
	style("Footer", "footer", "", `<w:color w:val="6C757D"/><w:sz w:val="18"/>`)
	out.WriteString(`<w:style w:type="character" w:styleId="Hyperlink"><w:name w:val="Hyperlink"/><w:rPr><w:color w:val="0B57D0"/><w:u w:val="single"/></w:rPr></w:style>` +
		`<w:style w:type="table" w:default="1" w:styleId="TableNormal"><w:name w:val="Normal Table"/><w:tblPr><w:tblInd w:w="0" w:type="dxa"/>` +
		`<w:tblCellMar><w:left w:w="108" w:type="dxa"/><w:right w:w="108" w:type="dxa"/></w:tblCellMar></w:tblPr></w:style>` +
		`<w:style w:type="table" w:styleId="TableGrid"><w:name w:val="Table Grid"/><w:basedOn w:val="TableNormal"/><w:tblPr><w:tblBorders>`)
	for _, side := range []string{"top", "left", "bottom", "right", "insideH", "insideV"} {
		fmt.Fprintf(&out, `<w:%s w:val="single" w:sz="4" w:space="0" w:color="CED4DA"/>`, side)
	}
	out.WriteString(`</w:tblBorders></w:tblPr></w:style></w:styles>`)
	return out.String()
}
