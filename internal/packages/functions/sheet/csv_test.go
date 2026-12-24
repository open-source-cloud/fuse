package sheet_test

import (
	"context"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"
)

func TestCSVRead_HeaderRowsAsObjects(t *testing.T) {
	out := run(t, newStore(), sheet.CSVReadFunctionID, map[string]any{
		"content": "\ufeffname,city\nAna,Curitiba\nBruno,\"São Paulo, SP\"\n",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{"name", "city"}, out.Data["columns"])
	assert.Equal(t, []any{
		map[string]any{"name": "Ana", "city": "Curitiba"},
		map[string]any{"name": "Bruno", "city": "São Paulo, SP"},
	}, out.Data["rows"])
	assert.Equal(t, 2, out.Data["count"])
	assert.Equal(t, false, out.Data["truncated"])
}

func TestCSVRead_SemicolonLatin1FromStore(t *testing.T) {
	// Arrange: a Brazilian export, ";" separated and Latin-1 encoded
	store := newStore()
	latin1, err := charmap.ISO8859_1.NewEncoder().String("cliente;cidade\nJoão;Maringá\n")
	require.NoError(t, err)
	_, err = store.Put(context.Background(), "imports/clientes.csv", []byte(latin1))
	require.NoError(t, err)

	// Act
	out := run(t, store, sheet.CSVReadFunctionID, map[string]any{
		"file": "imports/clientes.csv", "delimiter": ";", "encoding": "latin1",
	})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []any{map[string]any{"cliente": "João", "cidade": "Maringá"}}, out.Data["rows"])
}

func TestCSVRead_NoHeaderAndLimit(t *testing.T) {
	out := run(t, newStore(), sheet.CSVReadFunctionID, map[string]any{
		"content": "1,a\n2,b\n3,c\n", "header": false, "limit": 2,
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []any{[]any{"1", "a"}, []any{"2", "b"}}, out.Data["rows"])
	assert.Equal(t, true, out.Data["truncated"])
}

func TestCSVRead_Errors(t *testing.T) {
	tests := []struct {
		name string
		data map[string]any
		want string
	}{
		{name: "no source", data: map[string]any{}, want: "no file given"},
		{name: "bad delimiter", data: map[string]any{"content": "a", "delimiter": ";;"}, want: "delimiter"},
		{name: "bad encoding", data: map[string]any{"content": "a", "encoding": "ebcdic"}, want: "encoding"},
		{name: "escaping key", data: map[string]any{"file": "../workflows/x.json"}, want: "invalid file key"},
		{name: "missing file", data: map[string]any{"file": "nope.csv"}, want: "file not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, newStore(), sheet.CSVReadFunctionID, tt.data)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}

func TestCSVWrite_ObjectsWithColumnOrderInline(t *testing.T) {
	out := run(t, newStore(), sheet.CSVWriteFunctionID, map[string]any{
		"rows": []any{
			map[string]any{"name": "Ana", "total": 10.5},
			map[string]any{"name": "Bruno", "total": float64(3)},
		},
		"columns":   []any{"total", "name"},
		"delimiter": ";",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "total;name\n10.5;Ana\n3;Bruno\n", out.Data["content"])
	assert.Equal(t, 2, out.Data["count"])
}

func TestCSVWrite_ToStoreThenReadBack(t *testing.T) {
	store := newStore()
	write := run(t, store, sheet.CSVWriteFunctionID, map[string]any{
		"rows":     []any{map[string]any{"cidade": "Maringá"}},
		"file":     "exports/out.csv",
		"encoding": "windows-1252",
	})
	require.Equal(t, workflow.FunctionSuccess, write.Status, write.Data)
	assert.Equal(t, "exports/out.csv", write.Data["file"])
	assert.Equal(t, "", write.Data["content"])

	read := run(t, store, sheet.CSVReadFunctionID, map[string]any{"file": "exports/out.csv", "encoding": "windows-1252"})

	require.Equal(t, workflow.FunctionSuccess, read.Status, read.Data)
	assert.Equal(t, []any{map[string]any{"cidade": "Maringá"}}, read.Data["rows"])
}

func TestCSVWrite_MissingRows(t *testing.T) {
	out := run(t, newStore(), sheet.CSVWriteFunctionID, map[string]any{})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, sheet.ErrRowsRequired.Error(), out.Data["error"])
}

func TestCSVWrite_EscapeFormulas(t *testing.T) {
	rows := []any{[]any{"=HYPERLINK(\"http://x\")", "+1", "ok", "-2", "@cmd", "-2+3"}}

	plain := run(t, newStore(), sheet.CSVWriteFunctionID, map[string]any{"rows": rows, "header": false, "escapeFormulas": false})
	escaped := run(t, newStore(), sheet.CSVWriteFunctionID, map[string]any{"rows": rows, "header": false})

	require.Equal(t, workflow.FunctionSuccess, escaped.Status, escaped.Data)
	assert.Equal(t, "\"=HYPERLINK(\"\"http://x\"\")\",+1,ok,-2,@cmd,-2+3\n", plain.Data["content"])
	assert.Equal(t, "\"'=HYPERLINK(\"\"http://x\"\")\",+1,ok,-2,'@cmd,'-2+3\n", escaped.Data["content"])
}

func TestCSVRead_WideEmptyHeaderStaysSmall(t *testing.T) {
	// Arrange: a 20000 column header of empty names and 10000 rows of one cell
	header := strings.Repeat(",", 19999)
	body := strings.Repeat("x\n", 10000)
	store := newStore()
	putFile(t, store, "wide.csv", header+"\n"+body)

	// Act
	out := run(t, store, sheet.CSVReadFunctionID, map[string]any{"file": "wide.csv"})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{}, out.Data["columns"])
	assert.Equal(t, 10000, out.Data["count"])
	assert.Equal(t, map[string]any{}, out.Data["rows"].([]any)[0])
}

func TestCSVRead_TooManyColumnsFails(t *testing.T) {
	store := newStore()
	putFile(t, store, "wide.csv", strings.Repeat("a,", 1500)+"a\n")

	out := run(t, store, sheet.CSVReadFunctionID, map[string]any{"file": "wide.csv", "header": false})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, sheet.ErrTooManyColumns.Error(), out.Data["error"])
}

func TestCSVRead_CellBudgetTruncates(t *testing.T) {
	// Arrange: 2000 rows of 600 cells is 1.2M cells, over the 1M budget
	row := strings.Repeat("v,", 599) + "v\n"
	store := newStore()
	putFile(t, store, "big.csv", strings.Repeat(row, 2000))

	// Act
	out := run(t, store, sheet.CSVReadFunctionID, map[string]any{"file": "big.csv", "header": false, "limit": 5000})

	// Assert
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, true, out.Data["truncated"])
	assert.Equal(t, 1666, out.Data["count"])
}

func TestCSVWrite_ColumnsAsText(t *testing.T) {
	out := run(t, newStore(), sheet.CSVWriteFunctionID, map[string]any{
		"rows":    []any{map[string]any{"name": "Ana", "total": 10.5}},
		"columns": `["total", "name"]`,
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "total,name\n10.5,Ana\n", out.Data["content"])
}
