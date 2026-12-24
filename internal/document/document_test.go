package document

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func picture(t *testing.T, format string) []byte {
	t.Helper()
	img := image.NewNRGBA64(image.Rect(0, 0, 40, 20)) // 16 bits, which the PDF library cannot read
	var buf bytes.Buffer
	if format == "png" {
		require.NoError(t, png.Encode(&buf, img))
	} else {
		require.NoError(t, jpeg.Encode(&buf, img, nil))
	}
	return buf.Bytes()
}

func parseText(t *testing.T, markdown string) []Block {
	t.Helper()
	blocks, err := Parse(markdown, func(name string) ([]byte, error) {
		if format, ok := strings.CutPrefix(name, "logo."); ok {
			return picture(t, format), nil
		}
		return nil, errors.New("not found")
	})
	require.NoError(t, err)
	return blocks
}

const sample = `# Offer

For **Acme** & Sons, see [the site](https://example.com/?a=1&b=2).

- one
  1. nested
- two

> A quote

![Logo "x"](logo.png)

![Photo](logo.jpeg)

| Item | Total |
|:--|--:|
| A <b> | 1 |

` + "```\nif a < b {\n}\n```" + `

---

<!-- pagebreak -->

## End

Bye`

func TestParse_Blocks(t *testing.T) {
	blocks := parseText(t, sample)
	kinds := make([]Kind, len(blocks))
	for i, b := range blocks {
		kinds[i] = b.Kind
	}
	assert.Equal(t, []Kind{
		Heading, Paragraph, ListItem, ListItem, ListItem, Quote, Picture, Picture, Table, Code, Rule, PageBreak, Heading, Paragraph,
	}, kinds)
}

func TestParse_Inline(t *testing.T) {
	blocks := parseText(t, "a \\*b\\* &amp; **c *d***<br>`e`\n[f](javascript:alert(1)) [g](https://g.com)")

	require.Len(t, blocks, 1)
	assert.Equal(t, []Run{
		{Text: "a *b* & "}, {Text: "c ", Bold: true}, {Text: "d", Bold: true, Italic: true}, {Break: true},
		{Text: "e", Code: true}, {Text: " f "}, {Text: "g", Link: "https://g.com"},
	}, blocks[0].Runs)
}

func TestParse_NumberedListKeepsItsNumbers(t *testing.T) {
	blocks := parseText(t, "3. a\n4. b\n\ntext\n\n1. c")

	assert.Equal(t, []string{"3.", "4.", "", "1."}, []string{blocks[0].Marker, blocks[1].Marker, blocks[2].Marker, blocks[3].Marker})
	assert.NotEqual(t, blocks[0].List, blocks[3].List)
}

func TestParse_Refuses(t *testing.T) {
	broken := func(string) ([]byte, error) { return []byte("GIF89a"), nil }
	_, err := Parse("![x](a.gif)", broken)
	require.ErrorIs(t, err, ErrBadImage)

	_, err = Parse(strings.Repeat("a", maxMarkdownBytes+1), nil)
	require.ErrorIs(t, err, ErrTooLong)

	_, err = Parse(strings.Repeat("> ", 50)+"a", nil)
	require.ErrorIs(t, err, ErrTooLong)
}

func TestFill(t *testing.T) {
	out, err := Fill(
		"{{.name}} {{number .total 2 \"pt-BR\"}} {{date .due \"02/01/2006\"}}{{range .items}}\n| {{.}} |{{end}} {{markdown .raw}} {{if gt .big 1.0}}{{.big}}{{end}}",
		map[string]any{"name": "*A|B*", "total": 1234.5, "due": "2026-12-23", "items": []any{"x", "y"}, "raw": "**b**", "big": 1500000.0})

	require.NoError(t, err)
	assert.Equal(t, "\\*A\\|B\\* 1.234,50 23/12/2026\n| x |\n| y | **b** 1500000", out)
}

func TestFill_ValuesStayText(t *testing.T) {
	values := []string{"# title", "- item", "1. item", "![x](secret.png)", "<b>", "a\nb", "&amp;", "`code`", "~~x~~", `\`, "x\n---"}
	for _, value := range values {
		text, err := Fill("{{.v}}", map[string]any{"v": value})
		require.NoError(t, err)
		blocks := parseText(t, text)

		require.Len(t, blocks, 1, value)
		assert.Equal(t, Paragraph, blocks[0].Kind, value)
		assert.Equal(t, strings.ReplaceAll(value, "\n", " "), plain(blocks[0].Runs))
	}
}

func TestFill_Refuses(t *testing.T) {
	data := map[string]any{"n": 1 << 40, "s": strings.Repeat("a", 1000)}
	for name, source := range map[string]string{
		"missing field":    "{{.nope}}",
		"syntax":           "{{.n",
		"recursion":        `{{define "a"}}{{template "a"}}{{end}}{{template "a"}}`,
		"endless range":    "{{range .n}}{{end}}",
		"nested ranges":    "{{range 100000}}{{range 100000}}{{end}}{{end}}",
		"growing variable": `{{$x := .s}}{{range 40}}{{$x = printf "%s%s" $x $x}}{{end}}`,
		"print":            "{{print .s .s}}",
		"large output":     "{{range 100000}}{{$.s}}{{end}}",
	} {
		_, err := Fill(source, data)
		assert.Error(t, err, name)
	}
}

func TestPDF(t *testing.T) {
	data, missing, err := PDF(parseText(t, sample+" 🚀"), Options{Header: "H", Footer: "F", Numbers: true, Landscape: true})

	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(data, []byte("%PDF-")))
	assert.Equal(t, "🚀", missing)

	_, _, err = PDF(nil, Options{PageSize: "a9"})
	require.ErrorIs(t, err, ErrBadPage)
}

func TestWriters_TakeTextThatIsNotUTF8(t *testing.T) {
	blocks, opts := parseText(t, "# a\xe7\n\nb\xff"), Options{Title: "\xe7", Footer: "\xe7", Header: "\xe7", Author: "\xe7"}

	_, _, err := PDF(blocks, opts)
	require.NoError(t, err)
	data, err := DOCX(blocks, opts)
	require.NoError(t, err)
	parts(t, data)
	data, _, err = PPTX(blocks, opts)
	require.NoError(t, err)
	parts(t, data)
}

func TestPDF_LongContentEnds(t *testing.T) {
	long := strings.Repeat("word ", 5000)
	table := "| " + strings.Repeat("h ", 2000) + "| b |\n|--|--|\n| " + long + " | x |\n"
	for name, markdown := range map[string]string{
		"tall row": table, "one word": strings.Repeat("x", 20000), "deep list": "- a\n  - b\n    - c\n      - d\n        - " + long,
	} {
		data, _, err := PDF(parseText(t, markdown), Options{})
		require.NoError(t, err, name)
		assert.Greater(t, bytes.Count(data, []byte("/Type /Page\n")), 1, name)
	}
}

func TestWrap_KeepsAllTheText(t *testing.T) {
	fonts, err := newFontSet()
	require.NoError(t, err)
	text := "some words and averyveryverylongwordthatdoesnotfit in **a** line"

	lines := fonts.wrap([]Run{{Text: text}, {Text: "bold", Bold: true}}, 10, 60)

	joined := ""
	for _, l := range lines {
		assert.LessOrEqual(t, l.width(), 60.001)
		for _, w := range l {
			joined += w.Text
		}
	}
	assert.Equal(t, strings.ReplaceAll(text, " ", "")+"bold", strings.ReplaceAll(joined, " ", ""))
}

// parts reads an Office file and checks that each XML part is well formed and each link between
// parts goes somewhere.
func parts(t *testing.T, data []byte) map[string]string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	out := map[string]string{}
	for _, f := range r.File {
		rc, err := f.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(rc)
		require.NoError(t, err)
		require.NotContains(t, out, f.Name)
		out[f.Name] = string(content)
		if !strings.Contains(f.Name, "media/") {
			d := xml.NewDecoder(bytes.NewReader(content))
			for err == nil {
				_, err = d.Token()
			}
			require.ErrorIs(t, err, io.EOF, f.Name)
		}
	}
	for name, content := range out {
		if !strings.HasSuffix(name, ".rels") {
			continue
		}
		var rels struct {
			Items []struct {
				Target string `xml:"Target,attr"`
				Mode   string `xml:"TargetMode,attr"`
			} `xml:"Relationship"`
		}
		require.NoError(t, xml.Unmarshal([]byte(content), &rels))
		folder := strings.Split(strings.TrimSuffix(name[:strings.LastIndex(name, "/")], "_rels"), "/")
		for _, rel := range rels.Items {
			if rel.Mode == "External" {
				continue
			}
			base, target := folder[:len(folder)-1], rel.Target
			for strings.HasPrefix(target, "../") {
				base, target = base[:len(base)-1], target[3:]
			}
			assert.Contains(t, out, strings.Join(append(append([]string{}, base...), target), "/"), name)
		}
	}
	return out
}

func TestDOCX(t *testing.T) {
	data, err := DOCX(parseText(t, sample), Options{Header: "<H>", Footer: "F", Numbers: true, Author: "Me & you"})

	require.NoError(t, err)
	files := parts(t, data)
	body := files["word/document.xml"]
	assert.Contains(t, body, `<w:pStyle w:val="Heading1"/>`)
	assert.Contains(t, body, "if a &lt; b {")
	assert.Contains(t, body, `descr="Logo &#34;x&#34;"`)
	assert.Contains(t, files["word/_rels/document.xml.rels"], `Target="https://example.com/?a=1&amp;b=2" TargetMode="External"`)
	assert.Contains(t, files["word/header1.xml"], "&lt;H&gt;")
	assert.Contains(t, files["docProps/core.xml"], "<dc:title>Offer</dc:title><dc:creator>Me &amp; you</dc:creator>")
}

func TestPPTX(t *testing.T) {
	data, slides, err := PPTX(parseText(t, "# Cover\n\nSub\n\n"+sample), Options{Footer: "F", Numbers: true})

	require.NoError(t, err)
	files := parts(t, data)
	assert.Contains(t, files["ppt/slides/slide1.xml"], `type="ctrTitle"`)
	assert.Contains(t, files, fmt.Sprintf("ppt/slides/slide%d.xml", slides))
	assert.NotContains(t, files, fmt.Sprintf("ppt/slides/slide%d.xml", slides+1))
}

func TestPPTX_LongTableGoesOn(t *testing.T) {
	var b strings.Builder
	b.WriteString("## Items\n\n| Item | Total |\n|--|--|\n")
	for i := range 60 {
		fmt.Fprintf(&b, "| row %02d. | %d |\n", i, i)
	}

	data, slides, err := PPTX(parseText(t, b.String()+"\nafter"), Options{})

	require.NoError(t, err)
	assert.Greater(t, slides, 2)
	all := ""
	for name, content := range parts(t, data) {
		if strings.HasPrefix(name, "ppt/slides/slide") {
			all += content
			assert.Contains(t, content, ">Items<", name)
		}
	}
	for i := range 60 {
		assert.Equal(t, 1, strings.Count(all, fmt.Sprintf(">row %02d.<", i)))
	}
	assert.Contains(t, all, ">after<")
}

func TestPPTX_BlockTallerThanASlideEnds(t *testing.T) {
	_, slides, err := PPTX(parseText(t, "## A\n\n"+strings.Repeat("word ", 3000)+"\n\nb\n\n"), Options{})

	require.NoError(t, err)
	assert.LessOrEqual(t, slides, 3)
}
