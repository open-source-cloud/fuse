package pdf_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onePage makes a 200 by 200 point PDF with this content. /F is Helvetica, /Im a 1 pixel image and
// /Fm a form that draws the image over 50 by 50 of its own units. It has no index of objects, which
// PDFium rebuilds.
func onePage(content string) []byte {
	stream := func(dict, body string) string {
		return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(body), body)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R " +
			"/Resources << /Font << /F 5 0 R >> /XObject << /Im 6 0 R /Fm 7 0 R >> >> >>",
		stream("", content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", "0"),
		stream("/Type /XObject /Subtype /Form /BBox [0 0 200 200] /Resources << /XObject << /Im 6 0 R >> >>",
			"q 50 0 0 50 0 0 cm /Im Do Q"),
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	for i, o := range objects {
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	b.WriteString("trailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return []byte(b.String())
}

func TestText_LeavesOutSpacesThatDoNotShow(t *testing.T) {
	// A space is 278 thousandths wide in Helvetica: moving back by that much hides it.
	data := onePage("BT /F 10 Tf 20 150 Td [(I ) 278 (P ) 278 (I and other TA ) 278 (XES of a b)] TJ ET")

	err := engine.Read(context.Background(), data, "", func(_ context.Context, doc *pdf.Document) error {
		stored, err := doc.StoredText(0)
		require.NoError(t, err)
		require.Contains(t, stored, "I P I", "the file does have the spaces")
		text, err := doc.Text(0)
		require.NoError(t, err)
		layout, err := doc.Layout(0)
		require.NoError(t, err)

		assert.Equal(t, "IPI and other TAXES of a b", strings.TrimSpace(text))
		assert.Equal(t, "IPI and other TAXES of a b", layout.Markdown(10))
		return nil
	})
	require.NoError(t, err)
}

func TestHasLargeImage(t *testing.T) {
	tests := map[string]struct {
		content string
		want    bool
	}{
		"no image":                     {"BT /F 10 Tf 20 150 Td (Text) Tj ET", false},
		"image over 6% of the page":    {"q 50 0 0 50 10 10 cm /Im Do Q", true},
		"logo":                         {"q 20 0 0 20 10 10 cm /Im Do Q", false},
		"small images that add up":     {strings.Repeat("q 40 0 0 40 10 10 cm /Im Do Q ", 2), true},
		"image inside a form":          {"/Fm Do", true},
		"image in a form scaled down":  {"q 0.4 0 0 0.4 0 0 cm /Fm Do Q", false},
		"image in a form turned by 90": {"q 0 1 -1 0 100 0 cm /Fm Do Q", true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := engine.Read(context.Background(), onePage(tt.content), "", func(_ context.Context, doc *pdf.Document) error {
				got, err := doc.HasLargeImage(0)
				assert.Equal(t, tt.want, got)
				return err
			})
			require.NoError(t, err)
		})
	}
}

func TestLayoutText_ReadsTheLeftColumnFirst(t *testing.T) {
	// The file stores the right column before the left one, as some gazettes do.
	var content strings.Builder
	want := make([]string, 0, 12)
	for _, column := range []struct {
		name string
		x    int
	}{{"right", 105}, {"left", 5}} {
		for line := range 6 {
			fmt.Fprintf(&content, "BT /F 5 Tf %d %d Td (%s column with line %d) Tj ET\n", column.x, 150-10*line, column.name, line)
		}
	}
	for _, name := range []string{"left", "right"} {
		for line := range 6 {
			want = append(want, fmt.Sprintf("%s column with line %d", name, line))
		}
	}

	err := engine.Read(context.Background(), onePage(content.String()), "", func(_ context.Context, doc *pdf.Document) error {
		stored, err := doc.Text(0)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(stored, "right"), "the file does have the right column first")
		layout, err := doc.Layout(0)
		require.NoError(t, err)

		assert.Equal(t, strings.Join(want, "\n"), layout.Text())
		return nil
	})
	require.NoError(t, err)
}
