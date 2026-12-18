package sql_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func run(t *testing.T, pkg *workflow.Package, fn string, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(&workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})
			require.NoError(t, err)
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func TestQuery_InputErrors(t *testing.T) {
	tests := []struct {
		name string
		fn   string
		data map[string]any
		want string
	}{
		{name: "no sql", fn: sqlpkg.QueryFunctionID, data: map[string]any{"dsn": "x"}, want: sqlpkg.ErrSQLRequired.Error()},
		{name: "no dsn", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1"}, want: sqlpkg.ErrDSNRequired.Error()},
		{name: "bad driver", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1", "dsn": "x", "driver": "oracle"}, want: sqlpkg.ErrBadDriver.Error()},
		{name: "bad args", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1", "dsn": "x", "args": "1"}, want: sqlpkg.ErrBadArgs.Error()},
		{name: "read only exec", fn: sqlpkg.ExecFunctionID, data: map[string]any{"sql": "delete from t", "dsn": "x", "readOnly": true}, want: sqlpkg.ErrReadOnly.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, sqlpkg.New(), tt.fn, tt.data)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Equal(t, tt.want, out.Data["error"])
		})
	}
}

// engines returns the databases to run the integration tests against. Set DB_POSTGRES_DSN and
// DB_MYSQL_DSN (with parseTime=true) to enable them.
func engines(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if dsn := os.Getenv("DB_POSTGRES_DSN"); dsn != "" {
		out[sqlpkg.DriverPostgres] = dsn
	}
	if dsn := os.Getenv("DB_MYSQL_DSN"); dsn != "" {
		out[sqlpkg.DriverMySQL] = dsn
	}
	if len(out) == 0 {
		t.Skip("set DB_POSTGRES_DSN or DB_MYSQL_DSN to run against a real database")
	}
	return out
}

func placeholder(driver string, n int) string {
	if driver == sqlpkg.DriverMySQL {
		return "?"
	}
	return fmt.Sprintf("$%d", n)
}

func TestQueryAndExec_RealDatabase(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			pkg := sqlpkg.NewWithPools(pools)
			table := fmt.Sprintf("fuse_sql_test_%d", time.Now().UnixNano())
			conn := map[string]any{"driver": driver, "dsn": secrets.NewSecretValue(dsn)}
			with := func(extra map[string]any) map[string]any {
				m := map[string]any{}
				for k, v := range conn {
					m[k] = v
				}
				for k, v := range extra {
					m[k] = v
				}
				return m
			}
			created := run(t, pkg, sqlpkg.ExecFunctionID, with(map[string]any{
				"sql": "CREATE TABLE " + table + " (id INT PRIMARY KEY, name VARCHAR(200), created DATE)",
			}))
			require.Equal(t, workflow.FunctionSuccess, created.Status, created.Data)
			t.Cleanup(func() { run(t, pkg, sqlpkg.ExecFunctionID, with(map[string]any{"sql": "DROP TABLE " + table})) })

			// Act: insert with bound parameters, including one that looks like SQL
			insert := "INSERT INTO " + table + " (id, name, created) VALUES (" +
				placeholder(driver, 1) + ", " + placeholder(driver, 2) + ", " + placeholder(driver, 3) + ")"
			for i, name := range []string{"Ana", "x'); DROP TABLE " + table + "; --", "Bruno"} {
				out := run(t, pkg, sqlpkg.ExecFunctionID, with(map[string]any{
					"sql": insert, "args": []any{float64(i + 1), name, "2026-12-17"},
				}))
				require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
				assert.EqualValues(t, 1, out.Data["rowsAffected"])
			}
			query := run(t, pkg, sqlpkg.QueryFunctionID, with(map[string]any{
				"sql":   "SELECT id, name, created FROM " + table + " WHERE id >= " + placeholder(driver, 1) + " ORDER BY id",
				"args":  []any{float64(1)},
				"limit": 2,
			}))

			// Assert
			require.Equal(t, workflow.FunctionSuccess, query.Status, query.Data)
			assert.Equal(t, []string{"id", "name", "created"}, query.Data["columns"])
			assert.Equal(t, 2, query.Data["count"])
			assert.Equal(t, true, query.Data["truncated"])
			rows := query.Data["rows"].([]any)
			first := rows[0].(map[string]any)
			assert.EqualValues(t, 1, first["id"])
			assert.Equal(t, "Ana", first["name"])
			assert.Contains(t, first["created"], "2026-12-17")
			assert.Equal(t, "x'); DROP TABLE "+table+"; --", rows[1].(map[string]any)["name"])
		})
	}
}

func TestQuery_RefusesWrites(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange
			pkg := sqlpkg.New()
			table := fmt.Sprintf("fuse_sql_ro_%d", time.Now().UnixNano())
			conn := func(query string) map[string]any {
				return map[string]any{"driver": driver, "dsn": dsn, "sql": query}
			}
			require.Equal(t, workflow.FunctionSuccess,
				run(t, pkg, sqlpkg.ExecFunctionID, conn("CREATE TABLE "+table+" (id INT)")).Status)
			t.Cleanup(func() { run(t, pkg, sqlpkg.ExecFunctionID, conn("DROP TABLE "+table)) })

			// Act
			ddl := run(t, pkg, sqlpkg.QueryFunctionID, conn("DROP TABLE "+table))
			// postgres only: a data-modifying CTE starts with WITH, so the read-only transaction stops it
			hidden := run(t, pkg, sqlpkg.QueryFunctionID,
				conn("WITH gone AS (DELETE FROM "+table+" RETURNING id) SELECT * FROM gone"))

			// Assert
			assert.Equal(t, sqlpkg.ErrNotAQuery.Error(), ddl.Data["error"])
			if driver == sqlpkg.DriverPostgres {
				assert.Equal(t, workflow.FunctionError, hidden.Status)
				assert.Contains(t, fmt.Sprint(hidden.Data["error"]), "read-only")
			}
			still := run(t, pkg, sqlpkg.QueryFunctionID, conn("SELECT COUNT(*) AS n FROM "+table))
			assert.Equal(t, workflow.FunctionSuccess, still.Status, still.Data)
		})
	}
}

func TestIsReadStatement(t *testing.T) {
	tests := map[string]bool{
		"SELECT 1":                             true,
		"  (select 1) union select 2":          true,
		"with x as (select 1) select * from x": true,
		"show tables":                          true,
		"EXPLAIN SELECT 1":                     true,
		"delete from t":                        false,
		"DROP TABLE t":                         false,
		"selectx":                              false,
		"":                                     false,
	}
	for query, want := range tests {
		assert.Equal(t, want, sqlpkg.IsReadStatement(query), query)
	}
}
