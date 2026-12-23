package document

import (
	"bytes"
	"fmt"
	"html"
	"image"
	_ "image/jpeg" // pictures may be JPEG
	_ "image/png"  // or PNG
	"path"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// pageBreakComment starts a new page, or a new slide
const pageBreakComment = "<!-- pagebreak -->"

// maxDepth of nested quotes and lists
const maxDepth = 20

// ImageLoader returns the content of a picture named in the Markdown
type ImageLoader func(name string) ([]byte, error)

// Parse reads Markdown (CommonMark with tables, strikethrough and bare links). HTML is not
// supported and is kept as text, except for line breaks, comments and pageBreakComment.
func Parse(markdown string, load ImageLoader) ([]Block, error) {
	if len(markdown) > maxMarkdownBytes {
		return nil, ErrTooLong
	}
	source := []byte(valid(markdown))
	md := goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify))
	p := &parser{source: source, load: load, images: map[string]*Image{}}
	if err := p.blocks(md.Parser().Parse(text.NewReader(source)), context{}); err != nil {
		return nil, err
	}
	return p.out, nil
}

type parser struct {
	source     []byte
	load       ImageLoader
	out        []Block
	lists      int
	images     map[string]*Image
	imageBytes int
}

// context is where a block sits
type context struct {
	depth  int // nesting of any kind
	list   int // depth of lists, from 1; 0 is outside
	quote  bool
	marker *Block // the item whose first paragraph comes next
}

func (p *parser) add(b Block) error {
	if len(p.out) >= maxBlocks {
		return ErrTooLong
	}
	p.out = append(p.out, b)
	return nil
}

func (p *parser) blocks(parent ast.Node, c context) error {
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if err := p.block(n, c); err != nil {
			return err
		}
		c.marker = nil
	}
	return nil
}

func (p *parser) block(n ast.Node, c context) error {
	if c.depth > maxDepth {
		return fmt.Errorf("%w: too many nested lists or quotes", ErrTooLong)
	}
	switch n := n.(type) {
	case *ast.Heading:
		return p.text(n, Block{Kind: Heading, Level: n.Level})
	case *ast.Paragraph, *ast.TextBlock:
		return p.text(n, c.textBlock())
	case *ast.Blockquote:
		c.quote, c.depth = true, c.depth+1
		return p.blocks(n, c)
	case *ast.List:
		return p.list(n, c)
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		return p.add(Block{Kind: Code, Text: strings.TrimRight(p.lines(n), "\n")})
	case *ast.ThematicBreak:
		return p.add(Block{Kind: Rule})
	case *ast.HTMLBlock:
		return p.html(n, c)
	case *extast.Table:
		return p.table(n)
	}
	return p.blocks(n, c)
}

// textBlock returns the empty block a paragraph here goes in
func (c context) textBlock() Block {
	switch {
	case c.marker != nil:
		return *c.marker
	case c.list > 0:
		return Block{Kind: ListItem, Level: c.list - 1} // a second paragraph of an item
	case c.quote:
		return Block{Kind: Quote}
	}
	return Block{Kind: Paragraph}
}

func (p *parser) list(n *ast.List, c context) error {
	p.lists++
	id, number := p.lists, 0
	if n.IsOrdered() {
		number = n.Start
	}
	for item := n.FirstChild(); item != nil; item = item.NextSibling() {
		marker := Block{Kind: ListItem, Level: c.list, List: id, Marker: "•"}
		if n.IsOrdered() {
			marker.Number, marker.Marker = number, strconv.Itoa(number)+"."
			number++
		}
		if item.FirstChild() == nil {
			if err := p.add(marker); err != nil {
				return err
			}
			continue
		}
		if err := p.blocks(item, context{depth: c.depth + 1, list: c.list + 1, quote: c.quote, marker: &marker}); err != nil {
			return err
		}
	}
	return nil
}

func (p *parser) lines(n ast.Node) string {
	var b strings.Builder
	lines := n.Lines()
	for i := range lines.Len() {
		line := lines.At(i)
		b.Write(line.Value(p.source))
	}
	return b.String()
}

func (p *parser) html(n *ast.HTMLBlock, c context) error {
	raw := p.lines(n)
	if n.HasClosure() {
		raw += string(n.ClosureLine.Value(p.source))
	}
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, pageBreakComment) {
		return p.add(Block{Kind: PageBreak})
	}
	if strings.HasPrefix(raw, "<!--") {
		return nil
	}
	b := c.textBlock()
	b.Runs = []Run{{Text: raw}}
	return p.add(b)
}

func (p *parser) table(n *extast.Table) error {
	b := Block{Kind: Table}
	for _, a := range n.Alignments {
		align := Left
		switch a {
		case extast.AlignCenter:
			align = Center
		case extast.AlignRight:
			align = Right
		}
		b.Align = append(b.Align, align)
	}
	if len(b.Align) > maxTableColumns {
		return fmt.Errorf("%w: a table may have %d columns", ErrTooLong, maxTableColumns)
	}
	for r := n.FirstChild(); r != nil; r = r.NextSibling() {
		if len(b.Rows) >= maxBlocks {
			return ErrTooLong
		}
		row := make(Row, 0, len(b.Align))
		for cell := r.FirstChild(); cell != nil; cell = cell.NextSibling() {
			in := inline{parser: p}
			if err := in.walk(cell, Run{}); err != nil {
				return err
			}
			row = append(row, in.runs)
		}
		b.Rows = append(b.Rows, row)
	}
	return p.add(b)
}

// text adds a block with the text of n, and its pictures after it
func (p *parser) text(n ast.Node, b Block) error {
	in := inline{parser: p}
	if err := in.walk(n, Run{}); err != nil {
		return err
	}
	b.Runs = in.runs
	if strings.TrimSpace(plain(b.Runs)) != "" || len(in.images) == 0 {
		if err := p.add(b); err != nil {
			return err
		}
	}
	for _, img := range in.images {
		if err := p.add(Block{Kind: Picture, Image: img}); err != nil {
			return err
		}
	}
	return nil
}

// inline collects the runs of one block
type inline struct {
	parser *parser
	runs   []Run
	images []*Image
}

func (in *inline) add(r Run) {
	if r.Text == "" && !r.Break {
		return
	}
	if n := len(in.runs); n > 0 && !r.Break {
		last := in.runs[n-1]
		text := last.Text
		last.Text = r.Text
		if last == r {
			in.runs[n-1].Text = text + r.Text
			return
		}
	}
	in.runs = append(in.runs, r)
}

func (in *inline) walk(parent ast.Node, format Run) error {
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if err := in.node(n, format); err != nil {
			return err
		}
	}
	return nil
}

func (in *inline) node(n ast.Node, f Run) error {
	source := in.parser.source
	switch n := n.(type) {
	case *ast.Text:
		f.Text = unescape(n.Segment.Value(source), n.IsRaw())
		if n.SoftLineBreak() {
			f.Text += " "
		}
		in.add(f)
		if n.HardLineBreak() {
			in.add(Run{Break: true})
		}
		return nil
	case *ast.String:
		f.Text = string(n.Value)
		in.add(f)
		return nil
	case *ast.CodeSpan:
		f.Code = true
	case *ast.Emphasis:
		f.Bold, f.Italic = f.Bold || n.Level == 2, f.Italic || n.Level == 1
	case *extast.Strikethrough:
		f.Strike = true
	case *ast.Link:
		f.Link = safeLink(string(n.Destination))
	case *ast.AutoLink:
		f.Link, f.Text = safeLink(string(n.URL(source))), string(n.Label(source))
		in.add(f)
		return nil
	case *ast.RawHTML:
		in.html(n, f)
		return nil
	case *ast.Image:
		return in.image(n)
	}
	return in.walk(n, f)
}

func (in *inline) html(n *ast.RawHTML, f Run) {
	raw := string(n.Segments.Value(in.parser.source))
	switch tag := strings.ToLower(strings.ReplaceAll(raw, " ", "")); {
	case tag == "<br>" || tag == "<br/>":
		in.add(Run{Break: true})
	case strings.HasPrefix(raw, "<!--"):
	default:
		f.Text = raw
		in.add(f)
	}
}

func (in *inline) image(n *ast.Image) error {
	alt := inline{parser: &parser{source: in.parser.source}}
	if err := alt.walk(n, Run{}); err != nil {
		return err
	}
	img, err := in.parser.image(string(n.Destination))
	if err != nil {
		return err
	}
	named := *img
	named.Alt = plain(alt.runs)
	in.images = append(in.images, &named)
	return nil
}

func (p *parser) image(name string) (*Image, error) {
	if img, ok := p.images[name]; ok {
		return img, nil
	}
	if p.load == nil || len(p.images) >= maxImages {
		return nil, fmt.Errorf("%w: too many pictures", ErrTooLong)
	}
	data, err := p.load(name)
	if err != nil {
		return nil, fmt.Errorf("picture %s: %w", name, err)
	}
	if p.imageBytes += len(data); p.imageBytes > maxImageBytes {
		return nil, fmt.Errorf("%w: the pictures add up to more than %d bytes", ErrTooLong, maxImageBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width == 0 || cfg.Height == 0 || cfg.Width > maxImagePixels/cfg.Height {
		return nil, fmt.Errorf("picture %s: %w", name, ErrBadImage)
	}
	// Decoding it all here means the writers never see a damaged file.
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("picture %s: %w", name, ErrBadImage)
	}
	img := &Image{Name: path.Base(name), Format: format, Data: data, Width: cfg.Width, Height: cfg.Height}
	p.images[name] = img
	return img, nil
}

// safeLink keeps links that open a page, a mail or a call, and drops the rest, such as file: and
// javascript:.
func safeLink(link string) string {
	for _, scheme := range []string{"https://", "http://", "mailto:", "tel:"} {
		if len(link) > len(scheme) && strings.EqualFold(link[:len(scheme)], scheme) {
			return link
		}
	}
	return ""
}

// unescape resolves backslash escapes and entities, such as \* and &amp;, in one pass.
func unescape(b []byte, raw bool) string {
	if raw || !bytes.ContainsAny(b, `\&`) {
		return string(b)
	}
	var out strings.Builder
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' && i+1 < len(b) && util.IsPunct(b[i+1]) {
			i++
		} else if b[i] == '&' {
			// The longest entity name has 31 characters.
			if end := bytes.IndexByte(b[i:min(len(b), i+34)], ';'); end > 0 {
				out.WriteString(html.UnescapeString(string(b[i : i+end+1])))
				i += end
				continue
			}
		}
		out.WriteByte(b[i])
	}
	return out.String()
}
