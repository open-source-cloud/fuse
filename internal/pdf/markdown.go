package pdf

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	softHyphen = "\u00ad"
	// maxHeadingChars keeps a paragraph set in bold from becoming a heading.
	maxHeadingChars = 250
	// maxTableColumns bounds a table, so a page of scattered text does not become a wide one.
	maxTableColumns = 30
)

var (
	bulletPattern  = regexp.MustCompile(`^[•●▪■◦○‣∙·\x{f0b7}\x{f0a7}]\s*`)
	listPattern    = regexp.MustCompile(`^(?:[-–—*]\s+|\(?(?:\d{1,3}|[a-zA-Z]|[ivxlcIVXLC]{1,6})[.)]\s+)`)
	spacesPattern  = regexp.MustCompile(`\s+`)
	sentencePunct  = ".;,:"
	headingLevels  = []float64{1.8, 1.4, 1.15}
	markdownEscape = strings.NewReplacer("|", `\|`)
)

// PageLayout is the text of a page with its position, ready to be written as Markdown.
type PageLayout struct {
	blocks [][]row
	sizes  map[float64]int
}

// Layout reads a page (0 based).
func (d *Document) Layout(index int) (*PageLayout, error) {
	spans, err := d.spans(index)
	if err != nil {
		return nil, err
	}
	return newLayout(spans), nil
}

func newLayout(spans []span) *PageLayout {
	l := &PageLayout{sizes: map[float64]int{}}
	for _, s := range spans {
		l.sizes[roundSize(s.size)] += utf8.RuneCountInString(s.text)
	}
	l.blocks = readingOrder(segments(spans), 0)
	return l
}

func roundSize(size float64) float64 { return math.Round(size*2) / 2 }

// BodySize returns the font size most of the text uses. Headings are measured against it.
func BodySize(pages []*PageLayout) float64 {
	total := map[float64]int{}
	for _, p := range pages {
		for size, chars := range p.sizes {
			total[size] += chars
		}
	}
	body, most := 0.0, 0
	for size, chars := range total {
		if chars > most || (chars == most && size < body) {
			body, most = size, chars
		}
	}
	return body
}

// Text writes the page as plain text, one line for each line of a column, in the order a person
// reads it. The order in the file can be another one, such as the right column first.
func (l *PageLayout) Text() string {
	var b strings.Builder
	for _, block := range l.blocks {
		for _, r := range block {
			for i, cell := range r.cells {
				if i > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(strings.ReplaceAll(cell.text(), "\u00ad", "-"))
			}
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}

// Markdown writes the page. body is the document's text size, from BodySize.
func (l *PageLayout) Markdown(body float64) string {
	var parts []string
	for _, block := range l.blocks {
		w := &blockWriter{body: body, rows: block}
		w.measure()
		w.write()
		parts = append(parts, w.parts...)
	}
	return strings.Join(joinListItems(parts), "")
}

// joinListItems separates parts with a blank line, or a line break between items of a list.
func joinListItems(parts []string) []string {
	out := make([]string, 0, 2*len(parts))
	for i, p := range parts {
		if i > 0 {
			if isListItem(parts[i-1]) && isListItem(p) {
				out = append(out, "\n")
			} else {
				out = append(out, "\n\n")
			}
		}
		out = append(out, p)
	}
	return out
}

func isListItem(s string) bool { return strings.HasPrefix(s, "- ") }

// blockWriter writes one column of rows.
type blockWriter struct {
	body        float64
	rows        []row
	left, right float64
	parts       []string
}

func (w *blockWriter) measure() {
	w.left, w.right = math.Inf(1), math.Inf(-1)
	for _, r := range w.rows {
		w.left = min(w.left, r.cells[0].left)
		w.right = max(w.right, r.cells[len(r.cells)-1].right)
	}
}

func (w *blockWriter) write() {
	for i := 0; i < len(w.rows); {
		if n := tableLength(w.rows[i:]); n > 0 {
			w.parts = append(w.parts, tableMarkdown(w.rows[i:i+n]))
			i += n
			continue
		}
		n := w.paragraphLength(i)
		w.paragraph(w.rows[i : i+n])
		i += n
	}
}

// line is a row that is not part of a table, read as one line of text.
func line(r row) segment {
	joined := r.cells[0]
	joined.spans = slices.Clone(joined.spans)
	for _, c := range r.cells[1:] {
		for _, s := range c.spans {
			extend(&joined, s)
		}
	}
	return joined
}

func (w *blockWriter) paragraphLength(start int) int {
	n := 1
	for start+n < len(w.rows) {
		if tableLength(w.rows[start+n:]) > 0 || !w.sameParagraph(line(w.rows[start+n-1]), line(w.rows[start+n])) {
			break
		}
		n++
	}
	return n
}

// sameParagraph reports whether next carries on the text of prev.
func (w *blockWriter) sameParagraph(prev, next segment) bool {
	size := max(prev.size, next.size)
	text := next.text()
	switch {
	case math.Abs(prev.size-next.size) > 0.1*size,
		prev.bottom-next.top > 0.9*size,
		bulletPattern.MatchString(text) || listPattern.MatchString(text):
		return false
	case prev.bold() != next.bold(), isUpper(prev.text()) != isUpper(text):
		return false
	case w.level(prev) > 0:
		return true // a title wraps wherever it likes
	}
	// The first word of next would have fit on the line of prev, so the break was meant.
	word, _, _ := strings.Cut(text, " ")
	width := next.right - next.left
	wordWidth := width * float64(utf8.RuneCountInString(word)) / float64(max(1, utf8.RuneCountInString(text)))
	fits := prev.right+wordWidth+0.5*size < w.right
	return !fits || centered(prev, next)
}

// centered reports whether two lines share a center but not an edge.
func centered(a, b segment) bool {
	return math.Abs((a.left+a.right)-(b.left+b.right)) < 0.5*a.size && math.Abs(a.left-b.left) > a.size
}

// isUpper reports whether the text is written in capitals, as many titles are.
func isUpper(s string) bool {
	upper, lower := 0, 0
	for _, r := range s {
		switch {
		case unicode.IsUpper(r):
			upper++
		case unicode.IsLower(r):
			lower++
		}
	}
	return upper > 3 && upper > 9*lower
}

// level returns the heading level of a line: by size first, then bold text at body size.
func (w *blockWriter) level(s segment) int {
	if w.body > 0 {
		for i, ratio := range headingLevels {
			if s.size >= ratio*w.body {
				return i + 1
			}
		}
	}
	if s.bold() && s.size >= 0.95*w.body {
		return len(headingLevels) + 1
	}
	return 0
}

func (w *blockWriter) paragraph(rows []row) {
	first := line(rows[0])
	level := w.level(first)
	plain := joinLines(rows, false)
	if plain == "" {
		return
	}
	if level > 0 && isHeading(plain, level) {
		w.parts = append(w.parts, strings.Repeat("#", level)+" "+plain)
		return
	}
	text := joinLines(rows, true)
	if marker := bulletPattern.FindString(plain); marker != "" {
		text = "- " + strings.TrimSpace(bulletPattern.ReplaceAllString(text, ""))
	}
	w.parts = append(w.parts, text)
}

func isHeading(text string, level int) bool {
	if utf8.RuneCountInString(text) > maxHeadingChars || !strings.ContainsFunc(text, unicode.IsLetter) {
		return false
	}
	// At body size, a bold line that ends like a sentence or a label is only emphasis.
	bySize := level <= len(headingLevels)
	return bySize || !strings.ContainsAny(text[len(text)-1:], sentencePunct)
}

// joinLines joins the lines of a paragraph and the words split between them. With emphasis, bold
// text inside other text is marked.
func joinLines(rows []row, emphasis bool) string {
	var b strings.Builder
	for i, r := range rows {
		l := line(r)
		text := l.text()
		if emphasis && !l.bold() {
			text = emphasize(l)
		}
		if i > 0 && !strings.HasSuffix(b.String(), softHyphen) {
			b.WriteByte(' ')
		}
		b.WriteString(text)
	}
	return tidy(b.String())
}

func tidy(s string) string {
	s = strings.ReplaceAll(s, softHyphen, "")
	return strings.TrimSpace(spacesPattern.ReplaceAllString(s, " "))
}

func emphasize(l segment) string {
	var b strings.Builder
	for i := 0; i < len(l.spans); {
		j := i
		var run strings.Builder
		for j < len(l.spans) && l.spans[j].bold == l.spans[i].bold {
			run.WriteString(l.spans[j].text)
			j++
		}
		text := run.String()
		if inner := strings.TrimSpace(text); l.spans[i].bold && strings.ContainsFunc(inner, isWordRune) {
			text = strings.Replace(text, inner, "**"+inner+"**", 1)
		}
		b.WriteString(text)
		i = j
	}
	return strings.TrimSpace(b.String())
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// tableLength returns how many of the first rows are a table: at least two rows with two or more
// cells that line up. Lines that only carry on the cells above them count too.
func tableLength(rows []row) int {
	if len(rows) < 2 || len(rows[0].cells) < 2 || bulletPattern.MatchString(rows[0].cells[0].text()) {
		return 0
	}
	full, end := 1, 1
	for i := 1; i < len(rows); i++ {
		prev, r := rows[i-1], rows[i]
		size := r.cells[0].size
		if prev.bottom-r.top > 2.5*size || !aligned(rows[:i], r) {
			break
		}
		if len(r.cells) >= 2 {
			full++
		} else if prev.bottom-r.top >= 0.6*size || r.cells[0].left <= rows[0].cells[0].right {
			break // not the end of a cell that wraps
		}
		end = i + 1
	}
	if full < 2 {
		return 0
	}
	return end
}

// aligned reports whether the cells of r sit under cells of the rows above. One stray cell in
// four is allowed.
func aligned(above []row, r row) bool {
	above = above[max(0, len(above)-5):]
	matched := 0
	for _, c := range r.cells {
		if slices.ContainsFunc(above, func(a row) bool {
			return slices.ContainsFunc(a.cells, func(other segment) bool { return sharesEdge(other, c) })
		}) {
			matched++
		}
	}
	return 4*matched >= 3*len(r.cells)
}

// sharesEdge reports whether two cells are left aligned, right aligned or centered together.
func sharesEdge(a, b segment) bool {
	tolerance := 0.75 * max(a.size, b.size)
	return math.Abs(a.left-b.left) < tolerance ||
		math.Abs(a.right-b.right) < tolerance ||
		math.Abs((a.left+a.right)-(b.left+b.right)) < 2*tolerance
}

// tableColumns merges the horizontal extent of every cell into columns.
func tableColumns(rows []row) [][2]float64 {
	var extents [][2]float64
	for _, r := range rows {
		for _, c := range r.cells {
			extents = append(extents, [2]float64{c.left, c.right})
		}
	}
	slices.SortFunc(extents, func(a, b [2]float64) int {
		if a[0] < b[0] {
			return -1
		}
		if a[0] > b[0] {
			return 1
		}
		return 0
	})
	columns := [][2]float64{extents[0]}
	for _, e := range extents[1:] {
		last := &columns[len(columns)-1]
		if e[0] < last[1] {
			last[1] = max(last[1], e[1])
			continue
		}
		columns = append(columns, e)
	}
	return columns
}

func tableMarkdown(rows []row) string {
	columns := tableColumns(rows)
	if len(columns) < 2 || len(columns) > maxTableColumns {
		return linesMarkdown(rows)
	}
	grid := make([][]string, 0, len(rows))
	for i, r := range rows {
		cells := make([]string, len(columns))
		for _, c := range r.cells {
			k := 0
			for k < len(columns)-1 && c.left >= columns[k+1][0] {
				k++
			}
			cells[k] = strings.TrimSpace(cells[k] + " " + c.text())
		}
		if i > 0 && carriesOn(rows[i-1], r, cells) {
			last := grid[len(grid)-1]
			for k, text := range cells {
				last[k] = strings.TrimSpace(last[k] + " " + text)
			}
			continue
		}
		grid = append(grid, cells)
	}
	var b strings.Builder
	for i, cells := range grid {
		if i > 0 {
			b.WriteByte('\n')
		}
		for k, text := range cells {
			cells[k] = markdownEscape.Replace(tidy(strings.ReplaceAll(text, softHyphen+" ", "")))
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |")
		if i == 0 {
			b.WriteString("\n|" + strings.Repeat(" --- |", len(columns)))
		}
	}
	return b.String()
}

// carriesOn reports whether r is the second line of cells in the row above it: it is close to
// that row and has no text in the first column.
func carriesOn(prev, r row, cells []string) bool {
	return cells[0] == "" && prev.bottom-r.top < 0.6*r.cells[0].size
}

func linesMarkdown(rows []row) string {
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = tidy(line(r).text())
	}
	return strings.Join(lines, "\n\n")
}
