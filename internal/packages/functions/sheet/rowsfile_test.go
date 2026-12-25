package sheet_test

import (
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"
)

func TestCSVRead_RowsToAFile(t *testing.T) {
	const total = 20_000 // past the default limit of rows returned as values
	latin1, err := charmap.ISO8859_1.NewEncoder().String("nome;cidade;nota\n" + strings.Repeat("João;Maringá;\n", total))
	require.NoError(t, err)
	// Smaller than the CSV: reading it whole would fail
	store := newStore().WithMaxSize(1000)
	_, err = store.PutStream(t.Context(), "clientes.csv", strings.NewReader(latin1))
	require.NoError(t, err)

	out := run(t, store, sheet.CSVReadFunctionID, map[string]any{
		"file": "clientes.csv", "delimiter": ";", "encoding": "latin1", "output": "file", "rowsKey": "clientes.jsonl.gz",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, total, out.Data["count"])
	assert.Equal(t, false, out.Data["truncated"])
	assert.Equal(t, []string{"nome", "cidade", "nota"}, out.Data["columns"])
	assert.NotContains(t, out.Data, "rows")
	ref, err := rowfile.ParseRef(out.Data["rowsFile"])
	require.NoError(t, err)
	assert.Equal(t, "clientes.jsonl.gz", ref.File)
	count := 0
	require.NoError(t, rowfile.Read(t.Context(), store, ref, 0, func(_ int, row map[string]any) error {
		count++
		if count == total {
			assert.Equal(t, map[string]any{"nome": "João", "cidade": "Maringá"}, row)
		}
		return nil
	}))
	assert.Equal(t, total, count)
}

func TestCSVRead_RowsToAFileEdges(t *testing.T) {
	tests := map[string]struct {
		input     map[string]any
		want      string
		count     int
		truncated bool
	}{
		"byte order mark and limit": {input: map[string]any{"content": "\ufeffa\n1\n2\n3\n", "limit": 2}, count: 2, truncated: true},
		"only a header":             {input: map[string]any{"content": "a,b\n"}},
		"no header":                 {input: map[string]any{"content": "1,2\n", "header": false}, want: sheet.ErrFileNeedsHeader.Error()},
		"bad output":                {input: map[string]any{"content": "a\n", "output": "parquet"}, want: rowfile.ErrBadOutput.Error()},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if tt.input["output"] == nil {
				tt.input["output"] = "file"
			}

			out := run(t, newStore(), sheet.CSVReadFunctionID, tt.input)

			if tt.want != "" {
				assert.Equal(t, tt.want, out.Data["error"])
				return
			}
			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			assert.Equal(t, tt.count, out.Data["count"])
			assert.Equal(t, tt.truncated, out.Data["truncated"])
			assert.Equal(t, "a", out.Data["columns"].([]string)[0])
		})
	}
}
