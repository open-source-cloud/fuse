package sql_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// numbers is a query with n rows that needs no table.
func numbers(driver string, n int) string {
	if driver == sqlpkg.DriverPostgres {
		return fmt.Sprintf("SELECT i AS id, 'row ' || i AS name FROM generate_series(1, %d) AS i ORDER BY i", n)
	}
	digits := "(SELECT 0 AS d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4 " +
		"UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9)"
	return fmt.Sprintf("SELECT i AS id, CONCAT('row ', i) AS name FROM ("+
		"SELECT 1 + a.d + 10*b.d + 100*c.d + 1000*e.d + 10000*f.d + 100000*g.d AS i "+
		"FROM %[1]s a, %[1]s b, %[1]s c, %[1]s e, %[1]s f, %[1]s g) n WHERE i <= %[2]d ORDER BY i", digits, n)
}

func TestQuery_RowsToAFile(t *testing.T) {
	// More rows than a query may return as values
	const total = 120_000
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			store := files.New(objectstore.NewMemoryObjectStore())
			pkg := sqlpkg.NewWithPools(pools, nil, store)
			query := func(extra map[string]any) workflow.FunctionOutput {
				data := map[string]any{"driver": driver, "dsn": secrets.NewSecretValue(dsn), "sql": numbers(driver, total), "output": "file"}
				for k, v := range extra {
					data[k] = v
				}
				return run(t, pkg, sqlpkg.QueryFunctionID, data)
			}

			all := query(nil)
			some := query(map[string]any{"limit": 10, "file": "kept.jsonl.gz"})
			failed := query(map[string]any{"sql": "SELECT 1/0 AS n FROM missing_table", "file": "failed"})

			require.Equal(t, workflow.FunctionSuccess, all.Status, "%v", all.Data)
			assert.Equal(t, total, all.Data["count"])
			assert.Equal(t, false, all.Data["truncated"])
			assert.NotContains(t, all.Data, "rows")
			ref, err := rowfile.ParseRef(all.Data["rowsFile"])
			require.NoError(t, err)
			assert.Equal(t, "tmp/wf/e.jsonl.gz", ref.File)
			next := 0
			require.NoError(t, rowfile.Read(t.Context(), store, ref, 0, func(_ int, row map[string]any) error {
				next++
				if fmt.Sprint(row["id"]) != fmt.Sprint(next) || row["name"] != fmt.Sprintf("row %d", next) {
					return fmt.Errorf("row %d is %v", next, row)
				}
				return nil
			}))
			assert.Equal(t, total, next)

			require.Equal(t, workflow.FunctionSuccess, some.Status, "%v", some.Data)
			assert.Equal(t, 10, some.Data["count"])
			assert.Equal(t, true, some.Data["truncated"])
			assert.Equal(t, "kept.jsonl.gz", some.Data["rowsFile"].(map[string]any)["file"])

			assert.Equal(t, workflow.FunctionError, failed.Status)
			exists, err := store.Exists(t.Context(), "failed")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}

func TestQuery_RowsToAFileFollowTheDataModel(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			models := saved{"client": json.RawMessage(`{"type": "object", "required": ["id"], "properties": {
				"id": {"type": "integer"}, "address": {"type": "object", "properties": {"city": {"type": "string"}}}}}`)}
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			store := files.New(objectstore.NewMemoryObjectStore())
			pkg := sqlpkg.NewWithPools(pools, datamodel.NewRegistry(models), store)
			quote := map[string]string{sqlpkg.DriverPostgres: `"`, sqlpkg.DriverMySQL: "`"}[driver]
			query := func(id, key string) workflow.FunctionOutput {
				return run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{
					"driver": driver, "dsn": secrets.NewSecretValue(dsn), "output": "file", "file": key, "dataModel": "client",
					"sql": "SELECT " + id + " AS id, 'Curitiba' AS " + quote + "address.city" + quote,
				})
			}

			fits, bad := query("9007199254740993", "fits"), query("'x'", "bad")

			require.Equal(t, workflow.FunctionSuccess, fits.Status, "%v", fits.Data)
			ref, err := rowfile.ParseRef(fits.Data["rowsFile"])
			require.NoError(t, err)
			assert.Equal(t, "client@1", ref.DataModel, "the version is fixed")
			var got map[string]any
			require.NoError(t, rowfile.Read(t.Context(), store, ref, 0, func(_ int, row map[string]any) error {
				got = row
				return nil
			}))
			assert.Equal(t, map[string]any{"id": int64(9007199254740993), "address": map[string]any{"city": "Curitiba"}}, got)
			assert.Contains(t, bad.Data["error"], "row 1 does not fit the data model client")
		})
	}
}
