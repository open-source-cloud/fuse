package sheet_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"io"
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
	bomb := zipBomb(t, 200<<20)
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
	data := base64.StdEncoding.EncodeToString(farColumnWorkbook(t, 2000))

	withHeader := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": data})
	withoutHeader := run(t, newStore(), sheet.XLSXReadFunctionID, map[string]any{"contentBase64": data, "header": false})

	assert.Equal(t, workflow.FunctionError, withHeader.Status)
	assert.Contains(t, withHeader.Data["error"], sheet.ErrTooManyColumns.Error())
	assert.Equal(t, workflow.FunctionError, withoutHeader.Status)
	assert.Contains(t, withoutHeader.Data["error"], sheet.ErrTooManyColumns.Error())
}
