package sql_test

import (
	"cmp"
	"fmt"
	"os"
	"strings"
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
			finished := make(chan workflow.FunctionOutput, 1)
			result, err := f.Function(&workflow.ExecutionInfo{
				WorkflowID: "wf", ExecID: "e", Input: input, Finish: func(out workflow.FunctionOutput) { finished <- out },
			})
			require.NoError(t, err)
			if result.Async {
				return <-finished
			}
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
		{name: "timeout above the cap", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1", "dsn": "x", "timeout": 301}, want: sqlpkg.ErrBadTimeout.Error()},
		{name: "negative timeout", fn: sqlpkg.ExecFunctionID, data: map[string]any{"sql": "delete from t", "dsn": "x", "timeout": -1}, want: sqlpkg.ErrBadTimeout.Error()},
		{name: "timeout that would overflow", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1", "dsn": "x", "timeout": 18446744075}, want: sqlpkg.ErrBadTimeout.Error()},
		{name: "limit above the cap", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "select 1", "driver": "mysql", "dsn": mysqlDSN, "limit": 100001}, want: sqlpkg.ErrBadLimit.Error()},
		{name: "into outfile", fn: sqlpkg.QueryFunctionID, data: map[string]any{"sql": "SELECT * FROM t INTO OUTFILE '/tmp/x'", "driver": "mysql", "dsn": mysqlDSN}, want: sqlpkg.ErrIntoFile.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, sqlpkg.New(nil, nil), tt.fn, tt.data)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Equal(t, tt.want, out.Data["error"])
		})
	}
}

// mysqlDSN parses but is never dialed: these cases fail before any connection.
const mysqlDSN = "u:p@tcp(127.0.0.1:1)/d"

func TestWritesFile(t *testing.T) {
	cases := map[string]bool{
		"SELECT * FROM t INTO OUTFILE '/tmp/x'":                   true,
		"select a into   dumpfile '/tmp/x' from t":                true,
		"SELECT * FROM t /*!50000 INTO OUTFILE '/tmp/x' */":       true,
		"SELECT * FROM t /*M! INTO OUTFILE '/tmp/x' */":           true,
		"SELECT * FROM t\nINTO\n-- note\nOUTFILE '/tmp/x'":        true,
		"SELECT a FROM t WHERE 1--0 INTO DUMPFILE '/x'":           true,
		"SELECT 1 AS `a\\` INTO OUTFILE '/x'":                     true,
		"SELECT 'a\\' INTO OUTFILE '/x' -- '":                     true,
		"SELECT * FROM t INTO/**/OUTFILE '/x'":                    true,
		"SELECT 'outfile' AS s":                                   true, // fails closed on the word
		"SELECT a INTO @v FROM t":                                 false,
		"SELECT name, 'into' AS w FROM files WHERE kind = 'dump'": false,
	}
	for query, want := range cases {
		assert.Equal(t, want, sqlpkg.WritesFile(query), query)
	}
}

// engines returns the databases to run the integration tests against. Set DB_POSTGRES_DSN and
// DB_MYSQL_DSN or FUSE_TEST_MYSQL_DSN (with parseTime=true) to enable them.
func engines(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if dsn := os.Getenv("DB_POSTGRES_DSN"); dsn != "" {
		out[sqlpkg.DriverPostgres] = dsn
	}
	if dsn := cmp.Or(os.Getenv("DB_MYSQL_DSN"), os.Getenv("FUSE_TEST_MYSQL_DSN")); dsn != "" {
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
			pkg := sqlpkg.NewWithPools(pools, nil, nil)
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
			pkg := sqlpkg.New(nil, nil)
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

// TestQuery_DSNCannotReopenMultiStatements checks that dsn options that allow several
// statements per call (MySQL multiStatements, Postgres simple protocol) are forced off, so a
// query cannot commit its read-only transaction and run a write after it.
func TestQuery_DSNCannotReopenMultiStatements(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			pkg := sqlpkg.NewWithPools(pools, nil, nil)
			unsafe := dsn
			if driver == sqlpkg.DriverMySQL {
				unsafe += "&multiStatements=true&allowAllFiles=true"
			} else {
				unsafe += sep(dsn) + "default_query_exec_mode=simple_protocol"
			}
			table := fmt.Sprintf("fuse_sql_inject_%d", time.Now().UnixNano())
			conn := map[string]any{"driver": driver, "dsn": secrets.NewSecretValue(unsafe)}

			out := run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{
				"driver": conn["driver"], "dsn": conn["dsn"],
				"sql": "SELECT 1; COMMIT; CREATE TABLE " + table + " (id INT)",
			})

			assert.Equal(t, workflow.FunctionError, out.Status, out.Data)
			check := run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{
				"driver": conn["driver"], "dsn": secrets.NewSecretValue(dsn),
				"sql":  "SELECT COUNT(*) AS n FROM information_schema.tables WHERE table_name = " + placeholder(driver, 1),
				"args": []any{table},
			})
			require.Equal(t, workflow.FunctionSuccess, check.Status, check.Data)
			assert.EqualValues(t, 0, check.Data["rows"].([]any)[0].(map[string]any)["n"], "the write must not have run")
		})
	}
}

func sep(dsn string) string {
	if strings.Contains(dsn, "?") {
		return "&"
	}
	if strings.Contains(dsn, "://") {
		return "?"
	}
	return " "
}

func TestPools_EvictIdleAndClose(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	pools := sqlpkg.NewPoolsWithClock(func() time.Time { return now })
	pkg := sqlpkg.NewWithPools(pools, nil, nil)
	dsnA := secrets.NewSecretValue("postgres://u:p@127.0.0.1:1/a?connect_timeout=1")
	dsnB := secrets.NewSecretValue("postgres://u:p@127.0.0.1:1/b?connect_timeout=1")

	run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{"dsn": dsnA, "sql": "select 1"})
	assert.Equal(t, 1, pools.Len())

	now = now.Add(20 * time.Minute)
	run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{"dsn": dsnB, "sql": "select 1"})
	assert.Equal(t, 1, pools.Len(), "the idle pool for a is closed when b is opened")

	require.NoError(t, pools.Close())
	assert.Equal(t, 0, pools.Len())
}
