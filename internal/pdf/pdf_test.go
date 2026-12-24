package pdf_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// engine is shared so PDFium is compiled once.
var engine = pdf.New(pdf.Options{})

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: names come from the tests
	require.NoError(t, err)
	return data
}

func markdown(t *testing.T, name string) string {
	t.Helper()
	var out string
	err := engine.Read(context.Background(), fixture(t, name), "", func(_ context.Context, doc *pdf.Document) error {
		layout, err := doc.Layout(0)
		if err != nil {
			return err
		}
		out = layout.Markdown(pdf.BodySize([]*pdf.PageLayout{layout}))
		return nil
	})
	require.NoError(t, err)
	return out
}

func TestMarkdown_HeadingsTableListAndBold(t *testing.T) {
	want := strings.Join([]string{
		"# Monthly Report",
		"Issued on **23 December 2026** to Example Trading. This report lists what was found this month and is long enough to wrap to a second line of the page.",
		"## Open items",
		"| Code | Period | Due | Amount |\n| --- | --- | --- | --- |\n| 5952 | 10/2026 | 20/11/2026 | 1,234.56 |\n| 2089 | Q3 2026 | 31/10/2026 | 987.00 |",
		"## Notes",
		"- First note\n- Second note",
	}, "\n\n")

	assert.Equal(t, want, markdown(t, "report.pdf"))
}

func TestMarkdown_ReadsColumnsOneAfterTheOther(t *testing.T) {
	md := markdown(t, "columns.pdf")

	assert.True(t, strings.HasPrefix(md, "# Official Gazette of the City of Example\n\n#### ORDER No. 1 OF 22 DECEMBER 2026\n\n"))
	last := 0
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7"} {
		at := strings.Index(md, "\n#### ORDER No. "+n+" OF 22 DECEMBER 2026\n")
		require.Greater(t, at, last, "order %s is out of place", n)
		last = at
	}
	assert.Contains(t, md, "| 102 | South \\| East | 10 to 19 |")
	assert.Equal(t, 14, strings.Count(md, "The council sets the opening hours of the public library and asks every branch to publish them "+
		"at the entrance and on the city website before the first day of the month."), "no line of one column is mixed with the other")
}

func TestLacksText_TellsScansFromBlankAndTextPages(t *testing.T) {
	check := func(name string, page int) (lacks bool) {
		err := engine.Read(context.Background(), fixture(t, name), "", func(_ context.Context, doc *pdf.Document) error {
			text, err := doc.Text(page)
			if err != nil {
				return err
			}
			lacks, err = doc.LacksText(page, text)
			return err
		})
		require.NoError(t, err)
		return lacks
	}

	assert.True(t, check("scan.pdf", 0), "a picture of text")
	assert.False(t, check("scan.pdf", 1), "a blank page")
	assert.False(t, check("report.pdf", 0), "a page with text")
}

func TestRead_Errors(t *testing.T) {
	read := func(e *pdf.Engine, data []byte, password string) error {
		return e.Read(context.Background(), data, password, func(_ context.Context, doc *pdf.Document) error {
			_, _, err := doc.Render(0, 300)
			return err
		})
	}
	encrypted := fixture(t, "encrypted.pdf")

	require.ErrorIs(t, read(engine, encrypted, ""), pdf.ErrPassword)
	require.ErrorIs(t, read(engine, encrypted, "wrong"), pdf.ErrPassword)
	require.NoError(t, read(engine, encrypted, "secret"))
	require.ErrorIs(t, read(engine, []byte("not a pdf"), ""), pdf.ErrInvalid)
	require.ErrorIs(t, read(engine, nil, ""), pdf.ErrInvalid)
}

func TestRead_StopsAtTheTimeLimit(t *testing.T) {
	// The deadline passes inside fn, so the next call into the sandbox finds it stopped.
	quick := pdf.New(pdf.Options{Timeout: 30 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())

	err := quick.Read(ctx, fixture(t, "report.pdf"), "", func(_ context.Context, doc *pdf.Document) error {
		cancel()
		time.Sleep(20 * time.Millisecond)
		_, err := doc.Text(0)
		return err
	})

	require.ErrorIs(t, err, pdf.ErrTimeout)
}

func TestRead_StaysUnderTheMemoryLimit(t *testing.T) {
	small := pdf.New(pdf.Options{MaxMemoryMB: 24})
	render := func(dpi int) error {
		return small.Read(context.Background(), fixture(t, "report.pdf"), "", func(_ context.Context, doc *pdf.Document) error {
			_, _, err := doc.Render(0, dpi)
			return err
		})
	}

	require.NoError(t, render(72))
	require.Error(t, render(600), "a bitmap larger than the sandbox")
	require.NoError(t, render(72), "the engine works after a document that ran out of memory")
}

func TestRead_MemoryDoesNotGrowWithThePages(t *testing.T) {
	const pages = 200
	var kids, objects strings.Builder
	picture := strings.Repeat("x", 200<<10)
	for i := range pages {
		page, content, image := 3+3*i, 4+3*i, 5+3*i
		fmt.Fprintf(&kids, "%d 0 R ", page)
		fmt.Fprintf(&objects, "%d 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 100 100]/Contents %d 0 R"+
			"/Resources<</XObject<</I %d 0 R>>>>>>endobj\n", page, content, image)
		fmt.Fprintf(&objects, "%d 0 obj<</Length 5>>stream\n/I Do\nendstream endobj\n", content)
		fmt.Fprintf(&objects, "%d 0 obj<</Type/XObject/Subtype/Image/Width 512/Height 400/ColorSpace/DeviceGray"+
			"/BitsPerComponent 8/Length %d>>stream\n%s\nendstream endobj\n", image, len(picture), picture)
	}
	data := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		fmt.Sprintf("2 0 obj<</Type/Pages/Kids[%s]/Count %d>>endobj\n", kids.String(), pages) + objects.String() +
		"trailer<</Root 1 0 R>>\n%%EOF")
	small := pdf.New(pdf.Options{MaxMemoryMB: 32})

	scans := 0
	err := small.Read(context.Background(), data, "", func(_ context.Context, doc *pdf.Document) error {
		for i := range doc.PageCount() {
			lacks, err := doc.LacksText(i, "")
			if err != nil {
				return err
			}
			if lacks {
				scans++
			}
		}
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, pages, scans)
}

func TestRender_LowersTheResolutionOfHugePages(t *testing.T) {
	// A4 at 600 dpi is about 35 million pixels, under the limit. The page here is 200 inches wide.
	huge := []byte("%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 14400 14400]>>endobj\n" +
		"trailer<</Root 1 0 R>>\n%%EOF")

	err := engine.Read(context.Background(), huge, "", func(_ context.Context, doc *pdf.Document) error {
		img, dpi, err := doc.Render(0, 300)
		if err != nil {
			return err
		}
		assert.Less(t, dpi, 300)
		assert.LessOrEqual(t, img.Rect.Dx()*img.Rect.Dy(), 40_000_000)
		return nil
	})
	require.NoError(t, err)
}

func TestParsePages(t *testing.T) {
	for spec, want := range map[string][]int{
		"":        {0, 1, 2, 3, 4},
		"2":       {1},
		"1-3,5":   {0, 1, 2, 4},
		"4-":      {3, 4},
		"3, 1":    {2, 0},
		" 2 - 3 ": {1, 2},
	} {
		got, err := pdf.ParsePages(spec, 5)
		require.NoError(t, err, spec)
		assert.Equal(t, want, got, spec)
	}
	for _, spec := range []string{"0", "6", "3-1", "a", "1-9", "-2", ",", "1-5,1-5,1-5"} {
		_, err := pdf.ParsePages(spec, 5)
		require.ErrorIs(t, err, pdf.ErrBadPages, spec)
	}
}
