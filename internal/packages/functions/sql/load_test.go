package sql_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const markKey = "tmp/wf/e.mark"

// rowsFile writes n rows made by row, which gets numbers from 1.
func (d *database) rowsFile(n int, row func(i int) map[string]any) map[string]any {
	d.t.Helper()
	ref, err := rowfile.Write(d.t.Context(), d.files, "rows", "product@1", func(add func(any) error) error {
		for i := 1; i <= n; i++ {
			if err := add(row(i)); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(d.t, err)
	return ref.Output()
}

func (d *database) setMark(value string) {
	d.t.Helper()
	_, err := d.files.Put(d.t.Context(), markKey, []byte(value))
	require.NoError(d.t, err)
}

func (d *database) markIs() string {
	d.t.Helper()
	data, err := d.files.Get(d.t.Context(), markKey)
	require.NoError(d.t, err)
	return string(data)
}

func TestLoadRows_BatchesListsAndLastRowOfAKey(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		file := d.rowsFile(1203, func(i int) map[string]any {
			switch i {
			case 1202: // the key of row 1, saved in another batch
				return product("1", map[string]any{"stock": 77, "tags": []any{"z"}})
			case 1203: // the key of row 1201, in the same batch
				return product("1201", map[string]any{"stock": 88})
			}
			return product(fmt.Sprint(i), map[string]any{"stock": i})
		})

		for range 2 {
			d.setMark("0")
			out := d.must(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": file, "dataModel": nil})
			assert.Equal(t, 1203, out["count"])
			assert.Equal(t, "1203", d.markIs())
		}

		assert.Equal(t, "[1201|]", d.rows("", "COUNT(*) AS n", "n"))
		assert.Equal(t, "[1|77| 1201|88| 2|2|]", d.stocks("1", "1201", "2"))
		assert.Equal(t, "[2401|]", d.rows("_tags", "COUNT(*) AS n", "n"))
	})
}

func (d *database) stocks(codes ...string) string {
	d.t.Helper()
	data := d.must(sqlpkg.QueryFunctionID, map[string]any{
		"sql": "SELECT code, stock FROM " + d.quoted("") + " WHERE code IN ('" + strings.Join(codes, "','") + "') ORDER BY code",
	})
	rows := data["rows"].([]any)
	list := make([]string, 0, len(rows))
	for _, row := range rows {
		list = append(list, fmt.Sprintf("%v|%v|", row.(map[string]any)["code"], row.(map[string]any)["stock"]))
	}
	return fmt.Sprint(list)
}

func TestLoadRows_GoesOnFromTheMark(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		file := d.rowsFile(700, func(i int) map[string]any { return product(fmt.Sprint(i), nil) })
		d.setMark("690")

		out := d.must(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": file})

		assert.Equal(t, 700, out["count"])
		assert.Equal(t, "[10|]", d.rows("", "COUNT(*) AS n", "n"))
	})
}

func TestLoadRows_WrongRowStopsAndKeepsTheBatchesBefore(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		wrong := true
		row := func(i int) map[string]any {
			if i == 620 && wrong {
				return product("620", map[string]any{"stock": "many"})
			}
			return product(fmt.Sprint(i), nil)
		}

		failed := d.fails(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": d.rowsFile(700, row)})

		assert.Contains(t, failed, "row 620 does not fit the data model product")
		assert.Equal(t, "[500|]", d.rows("", "COUNT(*) AS n", "n"))
		assert.Equal(t, "500", d.markIs())

		wrong = false
		d.must(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": d.rowsFile(700, row)})
		assert.Equal(t, "[700|]", d.rows("", "COUNT(*) AS n", "n"))
	})
}

func TestLoadRows_LongRowsMakeSmallBatches(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.key = []any{"id"}
		d.models["product"] = json.RawMessage(`{"type": "object", "required": ["id"], "properties": {"id": {"type": "integer"}, "text": {"type": "string"}}}`)
		d.must(sqlpkg.CreateTableFunctionID, nil)
		long := strings.Repeat("á", 1<<20)
		file := d.rowsFile(7, func(i int) map[string]any {
			if i == 7 {
				return map[string]any{"id": "seven"}
			}
			return map[string]any{"id": i, "text": long}
		})

		d.fails(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": file})

		assert.Equal(t, "6", d.markIs(), "two rows of 2 MiB fill a batch")
	})
}

func TestLoadRows_RefusesATableWithoutTheKeyAndAChangedFile(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		file := d.rowsFile(3, func(i int) map[string]any { return product(fmt.Sprint(i), nil) })
		assert.Contains(t, d.fails(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": file}), sqlpkg.ErrNoUniqueKey.Error())

		d.must(sqlpkg.CreateTableFunctionID, nil)
		d.rowsFile(2, func(i int) map[string]any { return product(fmt.Sprint(i), nil) })
		assert.Contains(t, d.fails(sqlpkg.LoadRowsFunctionID, map[string]any{"rowsFile": file}), sqlpkg.ErrRowCount.Error())
	})
}

func TestLoadRows_InputErrors(t *testing.T) {
	d := newDatabase(t, sqlpkg.DriverMySQL, mysqlDSN)
	ref := map[string]any{"file": "a", "format": "jsonl"}
	for want, in := range map[string]map[string]any{
		rowfile.ErrBadRef.Error():  {"rowsFile": []any{}},
		"dataModel is required":    {"rowsFile": ref, "dataModel": nil},
		sqlpkg.ErrReadOnly.Error(): {"rowsFile": ref, "readOnly": true},
	} {
		out := d.call(sqlpkg.LoadRowsFunctionID, in)

		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], want)
	}
}
