package sheet_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

// workbook builds an XLSX with a "Vendas" sheet and an empty "Notas" sheet.
func workbook(t *testing.T) []byte {
	t.Helper()
	f := excelize.NewFile()
	_, err := f.NewSheet("Vendas")
	require.NoError(t, err)
	require.NoError(t, f.DeleteSheet("Sheet1"))
	_, err = f.NewSheet("Notas")
	require.NoError(t, err)
	rows := [][]any{
		{"title row, skipped by range"},
		{"produto", "qtd", "preco"},
		{"Caneca", 2, 19.9},
		{"Vaso", 1, 45},
		{"Chaveiro", 10, 5},
	}
	for i, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		require.NoError(t, f.SetSheetRow("Vendas", cell, &row))
	}
	buf, err := f.WriteToBuffer()
	require.NoError(t, err)
	return buf.Bytes()
}

func TestXLSXSheets_ListsSheetsInline(t *testing.T) {
	out := run(t, newStore(), sheet.XLSXSheetsFunctionID, map[string]any{
		"contentBase64": base64.StdEncoding.EncodeToString(workbook(t)),
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{"Vendas", "Notas"}, out.Data["sheets"])
}

func TestXLSXRead_RangeFromStore(t *testing.T) {
	// Arrange
	store := newStore()
	_, err := store.Put(context.Background(), "vendas.xlsx", workbook(t))
	require.NoError(t, err)

	// Act
	out := run(t, store, sheet.XLSXReadFunctionID, map[string]any{
		"file": "vendas.xlsx", "range": "A2:B4",
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{"produto", "qtd"}, out.Data["columns"])
	assert.Equal(t, []any{
		map[string]any{"produto": "Caneca", "qtd": "2"},
		map[string]any{"produto": "Vaso", "qtd": "1"},
	}, out.Data["rows"])
}

func TestXLSXRead_LimitAndUnknownSheet(t *testing.T) {
	store := newStore()
	_, err := store.Put(context.Background(), "vendas.xlsx", workbook(t))
	require.NoError(t, err)

	limited := run(t, store, sheet.XLSXReadFunctionID, map[string]any{
		"file": "vendas.xlsx", "sheet": "Vendas", "header": false, "limit": 2,
	})
	require.Equal(t, workflow.FunctionSuccess, limited.Status, limited.Data)
	assert.Equal(t, 2, limited.Data["count"])
	assert.Equal(t, true, limited.Data["truncated"])

	missing := run(t, store, sheet.XLSXReadFunctionID, map[string]any{"file": "vendas.xlsx", "sheet": "Nope"})
	assert.Equal(t, workflow.FunctionError, missing.Status)
	assert.Contains(t, missing.Data["error"], "sheet not found")

	badRange := run(t, store, sheet.XLSXReadFunctionID, map[string]any{"file": "vendas.xlsx", "range": "B4:A1"})
	assert.Equal(t, workflow.FunctionError, badRange.Status)
	assert.Equal(t, sheet.ErrBadRange.Error(), badRange.Data["error"])
}

func TestXLSXWrite_InlineWorkbook(t *testing.T) {
	out := run(t, newStore(), sheet.XLSXWriteFunctionID, map[string]any{
		"rows":  []any{map[string]any{"produto": "Caneca", "qtd": float64(2)}},
		"sheet": "Pedidos",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	data, err := base64.StdEncoding.DecodeString(out.Data["contentBase64"].(string))
	require.NoError(t, err)
	f, err := excelize.OpenReader(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, []string{"Pedidos"}, f.GetSheetList())
	rows, err := f.GetRows("Pedidos")
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"produto", "qtd"}, {"Caneca", "2"}}, rows)
}

func TestXLSXWrite_AppendToStoredFile(t *testing.T) {
	// Arrange: the first append creates the file with a header
	store := newStore()
	first := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{
		"rows": []any{map[string]any{"id": "1"}}, "file": "log.xlsx", "append": true,
	})
	require.Equal(t, workflow.FunctionSuccess, first.Status, first.Data)

	// Act: the second append adds rows after the last one, without a header
	second := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{
		"rows": []any{map[string]any{"id": "2"}, map[string]any{"id": "3"}}, "file": "log.xlsx", "append": true,
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, second.Status, second.Data)
	read := run(t, store, sheet.XLSXReadFunctionID, map[string]any{"file": "log.xlsx"})
	assert.Equal(t, []any{
		map[string]any{"id": "1"}, map[string]any{"id": "2"}, map[string]any{"id": "3"},
	}, read.Data["rows"])
}

func TestXLSXWrite_AppendNeedsFile(t *testing.T) {
	out := run(t, newStore(), sheet.XLSXWriteFunctionID, map[string]any{
		"rows": []any{[]any{"a"}}, "append": true,
	})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, sheet.ErrAppendNeedsFile.Error(), out.Data["error"])
}

func TestPackage_Validates(t *testing.T) {
	pkg := sheet.New(nil)

	require.NoError(t, pkg.Validate())
	assert.Len(t, pkg.Functions, 5)
}

// zipBomb returns a small valid workbook that carries a large zero-filled media entry.
func zipBomb(t *testing.T, size int) []byte {
	t.Helper()
	src, err := zip.NewReader(bytes.NewReader(workbook(t)), int64(len(workbook(t))))
	require.NoError(t, err)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	w.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestSpeed)
	})
	for _, f := range src.File {
		r, err := f.Open()
		require.NoError(t, err)
		dst, err := w.Create(f.Name)
		require.NoError(t, err)
		_, err = io.Copy(dst, r) //nolint:gosec // entries of a workbook built in this test
		require.NoError(t, err)
		_ = r.Close()
	}
	media, err := w.Create("xl/media/image1.bin")
	require.NoError(t, err)
	zeros := make([]byte, 1<<20)
	for written := 0; written < size; written += len(zeros) {
		_, err = media.Write(zeros)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func TestXLSXRead_RefusesZipBomb(t *testing.T) {
	bomb := zipBomb(t, 65<<20) // just over the 64 MiB unzip limit
	require.Less(t, len(bomb), 2<<20, "the bomb must be small on the wire")

	out := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{
		"contentBase64": base64.StdEncoding.EncodeToString(bomb), "sheet": "Vendas",
	})

	assert.Equal(t, workflow.FunctionError, out.Status, out.Data)
}

func TestXLSXWrite_AppendObjectsFollowExistingHeader(t *testing.T) {
	store := newStore()
	first := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{
		"file": "out/clientes.xlsx", "rows": []any{map[string]any{"nome": "Ana", "cidade": "Curitiba"}},
		"columns": []any{"nome", "cidade"},
	})
	require.Equal(t, workflow.FunctionSuccess, first.Status, first.Data)

	appended := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{
		"file": "out/clientes.xlsx", "append": true,
		"rows": []any{map[string]any{"cidade": "Maringá", "nome": "Bruno"}},
	})
	require.Equal(t, workflow.FunctionSuccess, appended.Status, appended.Data)

	read := run(t, store, sheet.XLSXReadFunctionID, map[string]any{"file": "out/clientes.xlsx"})
	require.Equal(t, workflow.FunctionSuccess, read.Status, read.Data)
	assert.Equal(t, []any{
		map[string]any{"nome": "Ana", "cidade": "Curitiba"},
		map[string]any{"nome": "Bruno", "cidade": "Maringá"},
	}, read.Data["rows"])
}

// farColumnWorkbook builds a sheet whose rows each hold one cell in the last column (XFD).
func farColumnWorkbook(t *testing.T, rows int) []byte {
	t.Helper()
	f := excelize.NewFile()
	sw, err := f.NewStreamWriter("Sheet1")
	require.NoError(t, err)
	for r := 1; r <= rows; r++ {
		cell, cellErr := excelize.CoordinatesToCellName(16384, r)
		require.NoError(t, cellErr)
		require.NoError(t, sw.SetRow(cell, []any{"x"}))
	}
	require.NoError(t, sw.Flush())
	buf, err := f.WriteToBuffer()
	require.NoError(t, err)
	return buf.Bytes()
}

func TestXLSXRead_FarColumnFailsInsteadOfGrowing(t *testing.T) {
	tests := []struct {
		name string
		rows int
		want error
	}{
		{name: "few rows, too wide", rows: 10, want: sheet.ErrTooManyColumns},
		{name: "many rows expand past the cell budget", rows: 2000, want: sheet.ErrXLSXTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := base64.StdEncoding.EncodeToString(farColumnWorkbook(t, tt.rows))

			withHeader := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": data})
			withoutHeader := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": data, "header": false})
			ranged := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": data, "range": "A1:XFD100"})

			for _, out := range []workflow.FunctionOutput{withHeader, withoutHeader, ranged} {
				assert.Equal(t, workflow.FunctionError, out.Status)
				assert.Contains(t, out.Data["error"], tt.want.Error())
			}
		})
	}
}

// rawXLSX zips parts as given, enough for the preflight to read.
func rawXLSX(t *testing.T, parts map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range parts {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(w, content)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// farRows returns n rows that each have one cell in column XFD.
func farRows(n int) string {
	var b strings.Builder
	for r := 1; r <= n; r++ {
		fmt.Fprintf(&b, `<row r="%d"><c r="XFD%d"><v>1</v></c></row>`, r, r)
	}
	return b.String()
}

func sheetXML(rows string) string {
	return `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + rows + `</sheetData></worksheet>`
}

func TestXLSXRead_PreflightRefusesExpandingFiles(t *testing.T) {
	var refs strings.Builder
	for r := 1; r <= 3000; r++ {
		fmt.Fprintf(&refs, `<row r="%d"><c r="A%d" t="s"><v>0</v></c></row>`, r, r)
	}
	var merges strings.Builder
	merges.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/><mergeCells>`)
	for i := 1; i <= 10001; i++ {
		fmt.Fprintf(&merges, `<mergeCell ref="A%d:B%d"/>`, i, i)
	}
	merges.WriteString(`</mergeCells></worksheet>`)

	tests := []struct {
		name  string
		parts map[string]string
	}{
		{name: "shared string longer than Excel allows", parts: map[string]string{
			"xl/sharedStrings.xml":     `<sst><si><t>` + strings.Repeat("a", 40000) + `</t></si></sst>`,
			"xl/worksheets/sheet1.xml": sheetXML(`<row r="1"><c r="A1" t="s"><v>0</v></c></row>`),
		}},
		{name: "one shared string referenced too often", parts: map[string]string{
			"xl/sharedStrings.xml":     `<sst><si><r><t>` + strings.Repeat("a", 15000) + `</t></r><r><t>` + strings.Repeat("b", 15000) + `</t></r></si></sst>`,
			"xl/worksheets/sheet1.xml": sheetXML(refs.String()),
		}},
		{name: "too many merged ranges", parts: map[string]string{
			"xl/worksheets/sheet1.xml": merges.String(),
		}},
		{name: "sheet outside xl/worksheets with backslashes", parts: map[string]string{
			"xl\\elsewhere\\data.xml": sheetXML(farRows(2000)),
		}},
		{name: "sheet under an upper case path", parts: map[string]string{
			"XL/WORKSHEETS/Sheet1.XML": sheetXML(farRows(2000)),
		}},
		{name: "shared strings under another case", parts: map[string]string{
			"xl/SharedStrings.xml":     `<sst><si><t>` + strings.Repeat("a", 40000) + `</t></si></sst>`,
			"xl/worksheets/sheet1.xml": sheetXML(`<row r="1"><c r="A1" t="s"><v>0</v></c></row>`),
		}},
		{name: "two parts whose names differ only by case", parts: map[string]string{
			"xl/worksheets/sheet1.xml": sheetXML(""),
			"xl/Worksheets/sheet1.xml": sheetXML(""),
		}},
		{name: "sheet declared as ISO-8859-1", parts: map[string]string{
			"xl/worksheets/sheet1.xml": latin1Decl + sheetXML(farRows(2000)),
		}},
		{name: "shared strings declared as ISO-8859-1", parts: map[string]string{
			"xl/sharedStrings.xml":     latin1Decl + `<sst><si><t>` + strings.Repeat("a", 40000) + `</t></si></sst>`,
			"xl/worksheets/sheet1.xml": sheetXML(`<row r="1"><c r="A1" t="s"><v>0</v></c></row>`),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": rawXLSX(t, tt.parts)})

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], sheet.ErrXLSXTooLarge.Error())
		})
	}
}

const latin1Decl = `<?xml version="1.0" encoding="ISO-8859-1"?>`

func TestXLSXRead_PreflightRefusesPartsItCannotParse(t *testing.T) {
	tests := []struct {
		name  string
		parts map[string]string
	}{
		{name: "unknown encoding", parts: map[string]string{
			"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="x-made-up"?>` + sheetXML(farRows(10)),
		}},
		{name: "broken sheet after its root element", parts: map[string]string{
			"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row r="1"><c r="A1"></row></sheetData></worksheet>`,
		}},
		{name: "broken shared strings", parts: map[string]string{
			"xl/sharedStrings.xml": `<sst><si><t>a</si></sst>`,
		}},
		{name: "XML part under a name that is not .xml", parts: map[string]string{
			"xl/worksheets/sheet1.bin": `<?xml version="1.0" encoding="x-made-up"?><worksheet/>`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": rawXLSX(t, tt.parts)})

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], sheet.ErrXLSXUnreadable.Error())
		})
	}
}

func TestXLSXWrite_AppendRefusesLatin1Sheet(t *testing.T) {
	store := newStore()
	putFile(t, store, "wide.xlsx", string(mustDecode(t, rawXLSX(t, map[string]string{
		"xl/worksheets/sheet1.xml": latin1Decl + sheetXML(farRows(2000)),
	}))))

	out := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{"file": "wide.xlsx", "append": true, "rows": []any{[]any{"x"}}})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], sheet.ErrXLSXTooLarge.Error())
}

func mustDecode(t *testing.T, b64 string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(b64)
	require.NoError(t, err)
	return b
}

func TestXLSXWrite_AppendRefusesExpandingSheet(t *testing.T) {
	store := newStore()
	putFile(t, store, "wide.xlsx", string(farColumnWorkbook(t, 2000)))

	out := run(t, store, sheet.XLSXWriteFunctionID, map[string]any{"file": "wide.xlsx", "append": true, "rows": []any{[]any{"x"}}})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], sheet.ErrXLSXTooLarge.Error())
}

func TestXLSXWrite_FormatsMakeNumbersAndDates(t *testing.T) {
	out := run(t, newStore(), sheet.XLSXWriteFunctionID, map[string]any{
		"columns": []any{"name", "total", "due"},
		"rows": []any{
			map[string]any{"name": "Ana", "total": "1234.5", "due": "2026-12-23"},
			map[string]any{"name": "Bia", "total": 10.0, "due": "soon"},
		},
		"formats": map[string]any{"total": `"R$" #,##0.00`, "due": "dd/mm/yyyy"},
	})
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)

	f, err := excelize.OpenReader(bytes.NewReader(mustDecode(t, out.Data["contentBase64"].(string))))
	require.NoError(t, err)
	rows, err := f.GetRows("Sheet1")
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"name", "total", "due"}, {"Ana", "R$ 1,234.50", "23/12/2026"}, {"Bia", "R$ 10.00", "soon"}}, rows)
	raw, err := f.GetCellValue("Sheet1", "B2", excelize.Options{RawCellValue: true})
	require.NoError(t, err)
	assert.Equal(t, "1234.5", raw)
}

func TestXLSXWrite_StyleOnlyOnNewSheets(t *testing.T) {
	store := newStore()
	write := func(data map[string]any) *excelize.File {
		data["rows"], data["file"] = []any{map[string]any{"a": "a long text in a cell"}}, "x.xlsx"
		out := run(t, store, sheet.XLSXWriteFunctionID, data)
		require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
		content, err := store.Get(context.Background(), "x.xlsx")
		require.NoError(t, err)
		f, err := excelize.OpenReader(bytes.NewReader(content))
		require.NoError(t, err)
		return f
	}

	plain := write(map[string]any{"style": false})
	panes, err := plain.GetPanes("Sheet1")
	require.NoError(t, err)
	assert.False(t, panes.Freeze)

	appended := write(map[string]any{"append": true})
	panes, err = appended.GetPanes("Sheet1")
	require.NoError(t, err)
	assert.False(t, panes.Freeze, "an existing sheet keeps its look")

	styled := write(map[string]any{})
	panes, err = styled.GetPanes("Sheet1")
	require.NoError(t, err)
	assert.True(t, panes.Freeze)
	width, err := styled.GetColWidth("Sheet1", "A")
	require.NoError(t, err)
	assert.InDelta(t, 24, width, 0.01)
}

func TestXLSXWrite_BadFormats(t *testing.T) {
	for _, formats := range []any{"0.00", map[string]any{"nope": "0.00"}, map[string]any{"a": 1.0}} {
		out := run(t, newStore(), sheet.XLSXWriteFunctionID, map[string]any{
			"rows": []any{map[string]any{"a": 1.0}}, "formats": formats,
		})
		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], "formats must be")
	}
}
