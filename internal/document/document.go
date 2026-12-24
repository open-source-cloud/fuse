// Package document turns Markdown into PDF, Word and PowerPoint files. A document is parsed once
// into blocks, and each format has a writer that lays the blocks out.
package document

import (
	"errors"
	"strings"
)

var (
	// ErrTooLong is returned for Markdown over maxMarkdownBytes, or a document with too many parts
	ErrTooLong = errors.New("the document is too long")
	// ErrBadPage is returned for an unknown page size
	ErrBadPage = errors.New("pageSize must be a4 or letter")
	// ErrBadImage is returned for a picture that cannot be used
	ErrBadImage = errors.New("pictures must be PNG or JPEG, up to 40 million pixels")
)

const (
	maxMarkdownBytes = 4 << 20
	maxBlocks        = 50_000
	maxTableColumns  = 40
	maxImages        = 200
	maxImagePixels   = 40_000_000
	maxImageBytes    = 64 << 20
)

// Kind tells what a block is
type Kind int

// Kinds of block
const (
	Paragraph Kind = iota
	Heading
	ListItem
	Quote
	Code
	Table
	Picture
	Rule
	PageBreak
)

// Block is a part of a document that takes the width of the page
type Block struct {
	Kind  Kind
	Level int   // of a heading, 1 to 6, or the depth of a list item, from 0
	Runs  []Run // text of a paragraph, heading, list item or quote

	Marker string // number of an item of a numbered list, such as "3."
	List   int    // the list an item belongs to, from 1
	Number int    // the item's number, or 0 in a bulleted list

	Text  string // of a code block
	Rows  []Row  // of a table; the first one is the header
	Align []Align
	Image *Image
}

// Row is a row of a table
type Row [][]Run

// Align is the alignment of a table column
type Align int

// Column alignments
const (
	Left Align = iota
	Center
	Right
)

// Run is text with one format. A Break run starts a new line.
type Run struct {
	Text               string
	Bold, Italic, Code bool
	Strike, Break      bool
	Link               string
}

// Image is a decoded picture
type Image struct {
	Name          string
	Format        string // png or jpeg
	Data          []byte
	Width, Height int
	Alt           string
}

// Options of a document
type Options struct {
	Title     string
	Author    string
	PageSize  string // a4 (default) or letter
	Landscape bool
	Header    string // text at the top of each page
	Footer    string // text at the bottom left of each page
	Numbers   bool   // page numbers at the bottom right
}

// valid replaces bytes that are not UTF-8, which the writers cannot take
func valid(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

func (o Options) valid() Options {
	o.Title, o.Author, o.Header, o.Footer = valid(o.Title), valid(o.Author), valid(o.Header), valid(o.Footer)
	return o
}

// page returns the width and height of the page in millimeters
func (o Options) page() (w, h float64, err error) {
	switch strings.ToLower(o.PageSize) {
	case "", "a4":
		w, h = 210, 297
	case "letter":
		w, h = 215.9, 279.4
	default:
		return 0, 0, ErrBadPage
	}
	if o.Landscape {
		w, h = h, w
	}
	return w, h, nil
}

// plain joins the text of runs
func plain(runs []Run) string {
	var b strings.Builder
	for _, r := range runs {
		if r.Break {
			b.WriteByte(' ')
			continue
		}
		b.WriteString(r.Text)
	}
	return b.String()
}

// titleOf returns the title for the file's properties: the option, or the first heading.
func titleOf(blocks []Block, opts Options) string {
	if opts.Title != "" {
		return opts.Title
	}
	for _, b := range blocks {
		if b.Kind == Heading {
			return plain(b.Runs)
		}
	}
	return ""
}

func columnsOf(rows []Row) int {
	n := 0
	for _, r := range rows {
		n = max(n, len(r))
	}
	return n
}

const (
	lineLetters  = 90 // about what fits in the width of a page, in the text of a table
	shortColumn  = 18 // letters
	columnMargin = 3  // letters
)

// columnWeights shares the width of a table by the longest text of each column. When that is more
// than a line, short columns such as dates and amounts keep their width and the others share the
// rest.
func columnWeights(rows []Row) []float64 {
	weights := make([]float64, columnsOf(rows))
	for _, r := range rows {
		for i, cell := range r {
			weights[i] = max(weights[i], float64(min(len([]rune(plain(cell))), lineLetters)))
		}
	}
	short, long := 0.0, 0.0
	for i := range weights {
		weights[i] += columnMargin
		if weights[i] <= shortColumn {
			short += weights[i]
		} else {
			long += weights[i]
		}
	}
	scale, total := 1.0, short+long
	if total > lineLetters && long > 0 && short < lineLetters*0.6 {
		scale, total = (lineLetters-short)/long, lineLetters
	}
	for i, w := range weights {
		if w > shortColumn {
			w *= scale
		}
		weights[i] = w / total
	}
	return weights
}
