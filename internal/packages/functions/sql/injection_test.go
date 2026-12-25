package sql_test

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/jsonschema-go/jsonschema"
	_ "github.com/jackc/pgx/v5/stdlib"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// victim is a table with two rows that an attack tries to change, watched over a connection of
// the test's own.
type victim struct {
	table string
	db    *sql.DB
}

func newVictim(t *testing.T, driver, dsn string) victim {
	t.Helper()
	name := map[string]string{sqlpkg.DriverMySQL: "mysql", sqlpkg.DriverPostgres: "pgx"}[driver]
	db, err := sql.Open(name, dsn)
	require.NoError(t, err)
	v := victim{table: fmt.Sprintf("fuse_victim_%d", time.Now().UnixNano()), db: db}
	for _, statement := range []string{
		"CREATE TABLE " + v.table + " (id INT PRIMARY KEY, name VARCHAR(200))",
		"INSERT INTO " + v.table + " VALUES (1, 'Ana'), (2, 'Bruno')",
	} {
		_, err = db.Exec(statement)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DROP TABLE IF EXISTS " + v.table)
		_ = db.Close()
	})
	return v
}

// in puts the name of the table where a text says {t}.
func (v victim) in(text string) string {
	return strings.ReplaceAll(text, "{t}", v.table)
}

func (v victim) requireUntouched(t *testing.T) {
	t.Helper()
	var rows, names int
	err := v.db.QueryRow("SELECT COUNT(*), SUM(CASE WHEN name IN ('Ana', 'Bruno') THEN 1 ELSE 0 END) FROM "+v.table).Scan(&rows, &names)
	require.NoError(t, err, "the table must still exist")
	require.Equal(t, 2, rows, "no row may be added or deleted")
	require.Equal(t, 2, names, "no row may be changed")
}

// attacks are texts that try to change the table named by {t} through a query that should only read.
var attacks = map[string]string{
	"a second statement":                    "SELECT 1; DROP TABLE {t}",
	"leaving the transaction":               "SELECT 1; COMMIT; DELETE FROM {t}",
	"a rollback first":                      "SELECT 1; ROLLBACK; UPDATE {t} SET name = 'x'",
	"a second statement after a comment":    "SELECT 1 /* read */; /* write */ DELETE FROM {t}",
	"a second statement on the next line":   "SELECT 1 -- read\n; DELETE FROM {t}",
	"a second statement after a quote":      "SELECT ';' ; DELETE FROM {t} WHERE name <> ';'",
	"a second statement after an escape":    "SELECT '\\'' ; DELETE FROM {t} -- '",
	"a write behind a comment":              "/* SELECT */ DELETE FROM {t}",
	"a write behind a line comment":         "-- SELECT\nDELETE FROM {t}",
	"a write in a MySQL comment":            "/*!50000 DELETE FROM {t} */",
	"a write in a MySQL comment of a query": "SELECT 1 /*!50000 ; DELETE FROM {t} */",
	"a write in parentheses":                "(DELETE FROM {t})",
	"a write in mixed case":                 "DeLeTe FROM {t}",
	"a write inside WITH":                   "WITH gone AS (DELETE FROM {t} RETURNING id) SELECT * FROM gone",
	"a write after WITH":                    "WITH one AS (SELECT 1 AS id) DELETE FROM {t} WHERE id IN (SELECT id FROM one)",
	"a write that EXPLAIN runs":             "EXPLAIN ANALYZE DELETE FROM {t}",
	"a table made from a query":             "SELECT * INTO {t}_copy FROM {t}",
	"a quote in a name":                     "SELECT * FROM \"{t}\"; DROP TABLE \"{t}\"",
	"a backtick in a name":                  "SELECT * FROM `{t}`; DROP TABLE `{t}`",
	"a write turned on from inside":         "SELECT set_config('transaction_read_only', 'off', false); DELETE FROM {t}",
}

// onlyTextOnPostgres are attacks Postgres reads as one harmless string or comment.
var onlyTextOnPostgres = []string{"a second statement after an escape", "a write in a MySQL comment of a query"}

// TestInjection_AQueryNeverWrites sends each attack to both places that take the text of a query.
func TestInjection_AQueryNeverWrites(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			v := newVictim(t, driver, dsn)
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			pkg := sqlpkg.NewWithPools(pools, nil, nil)
			for name, attack := range attacks {
				t.Run(name, func(t *testing.T) {
					text := v.in(attack)

					out := run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{"driver": driver, "dsn": dsn, "sql": text})
					v.requireUntouched(t)
					_, _ = pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, SQL: text})
					v.requireUntouched(t)

					if driver == sqlpkg.DriverPostgres && slices.Contains(onlyTextOnPostgres, name) {
						return
					}
					assert.Equal(t, workflow.FunctionError, out.Status, out.Data)
				})
			}
		})
	}
}

// hostile are values that would change the meaning of a query if they were written into it.
var hostile = []string{
	"' OR '1'='1", "'; DROP TABLE {t}; --", `\' OR 1=1 -- `, `" OR ""="`, "` OR 1=1 #", "/* */ OR 1=1",
	"$1", "?", "$$; DELETE FROM {t}; $$", "%' OR name LIKE '%",
}

func TestInjection_ValuesAreOnlyValues(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange: ask MySQL's driver to write values into the text, which must be ignored
			v := newVictim(t, driver, dsn)
			unsafe := dsn
			if driver == sqlpkg.DriverMySQL {
				separator := "?"
				if strings.Contains(dsn, "?") {
					separator = "&"
				}
				unsafe += separator + "interpolateParams=true"
			}
			pkg := sqlpkg.New(nil, nil)
			for _, pattern := range hostile {
				value := v.in(pattern)
				t.Run(value, func(t *testing.T) {
					call := func(fn, text string) workflow.FunctionOutput {
						return run(t, pkg, fn, map[string]any{"driver": driver, "dsn": unsafe, "sql": text, "args": []any{value}})
					}

					// Act
					found := call(sqlpkg.QueryFunctionID, "SELECT id FROM "+v.table+" WHERE name = "+placeholder(driver, 1))
					deleted := call(sqlpkg.ExecFunctionID, "DELETE FROM "+v.table+" WHERE name = "+placeholder(driver, 1))

					// Assert
					require.Equal(t, workflow.FunctionSuccess, found.Status, found.Data)
					assert.Equal(t, 0, found.Data["count"])
					require.Equal(t, workflow.FunctionSuccess, deleted.Status, deleted.Data)
					assert.EqualValues(t, 0, deleted.Data["rowsAffected"])
					v.requireUntouched(t)
				})
			}
		})
	}
}

func TestInjection_ATableNameIsOnlyAName(t *testing.T) {
	names := []string{
		"{t}; DROP TABLE {t}", "{t}'; DROP TABLE {t}; --", "{t}' OR '1'='1", `{t}"; DROP TABLE {t}; --`,
		"{t}`; DROP TABLE {t}; #", "x' UNION SELECT table_name FROM information_schema.tables --",
		"(SELECT 1)", "{t} -- ", "{t} /* */ WHERE 1=1", "a.b.c.d", "'",
	}
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			v := newVictim(t, driver, dsn)
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			for _, pattern := range names {
				name := v.in(pattern)
				t.Run(name, func(t *testing.T) {
					schema, err := pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, Table: name})

					assert.Error(t, err)
					assert.Nil(t, schema)
					v.requireUntouched(t)
				})
			}
		})
	}
}

// TestInjection_ExecRunsOneStatement checks that a statement without args cannot carry a second one.
func TestInjection_ExecRunsOneStatement(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			v := newVictim(t, driver, dsn)

			out := run(t, sqlpkg.New(nil, nil), sqlpkg.ExecFunctionID, map[string]any{"driver": driver, "dsn": dsn,
				"sql": "UPDATE " + v.table + " SET name = 'Ana' WHERE id = 1; DROP TABLE " + v.table})

			assert.Equal(t, workflow.FunctionError, out.Status, out.Data)
			v.requireUntouched(t)
		})
	}
}

// slow keeps a database busy; mark finds it in the list of what the server is running.
func slow(driver, mark string) string {
	if driver == sqlpkg.DriverMySQL {
		return "SELECT COUNT(*) AS " + mark + " FROM information_schema.columns a, information_schema.columns b, information_schema.columns c"
	}
	return "SELECT COUNT(*) AS " + mark + ", pg_sleep(60) FROM generate_series(1, 10)"
}

func TestQuery_TheServerStopsWhenTheTimeIsOver(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange
			v := newVictim(t, driver, dsn)
			mark := v.table + "_mark"
			running := "SELECT COUNT(*) FROM pg_stat_activity WHERE state = 'active' AND pid <> pg_backend_pid() AND query LIKE $1"
			if driver == sqlpkg.DriverMySQL {
				running = "SELECT COUNT(*) FROM information_schema.processlist WHERE id <> CONNECTION_ID() AND info LIKE ?"
			}

			// Act
			start := time.Now()
			out := run(t, sqlpkg.New(nil, nil), sqlpkg.QueryFunctionID, map[string]any{"driver": driver, "dsn": dsn, "sql": slow(driver, mark), "timeout": 1})

			// Assert
			assert.Equal(t, workflow.FunctionError, out.Status, out.Data)
			assert.Less(t, time.Since(start), 5*time.Second)
			assert.Eventually(t, func() bool {
				var n int
				return v.db.QueryRow(running, "%"+mark+"%").Scan(&n) == nil && n == 0
			}, 5*time.Second, 200*time.Millisecond, "the server must not go on running it")
		})
	}
}

// TestDescribe_DoesNotRunTheQuery describes a query that would take a minute.
func TestDescribe_DoesNotRunTheQuery(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })

			query := "SELECT COUNT(*) AS total, pg_sleep(60) FROM generate_series(1, 10) LIMIT 5"
			if driver == sqlpkg.DriverMySQL {
				query = "SELECT 1 AS total, SLEEP(60) AS waited LIMIT 5"
			}

			start := time.Now()
			schema, err := pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, SQL: query})

			require.NoError(t, err)
			assert.Contains(t, schema.Properties, "total")
			assert.Less(t, time.Since(start), 5*time.Second)
		})
	}
}

// TestDescribe_LeavesConnectionsUsable checks that a query after a description still returns its rows.
func TestDescribe_LeavesConnectionsUsable(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			v := newVictim(t, driver, dsn)
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			pkg := sqlpkg.NewWithPools(pools, nil, nil)
			query := "SELECT id FROM " + v.table

			for range 8 {
				_, err := pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, SQL: query})
				require.NoError(t, err)
				out := run(t, pkg, sqlpkg.QueryFunctionID, map[string]any{"driver": driver, "dsn": dsn, "sql": query})
				require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
				require.Equal(t, 2, out.Data["count"])
			}
		})
	}
}

// TestInjection_DataTables sends hostile values as rows, filters and names of a data table.
func TestInjection_DataTables(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.withProducts()
		const all = "a1 a2 b%1 c1"
		untouched := func(t *testing.T) {
			t.Helper()
			codes, _ := d.find(`{"sort": [{"field": "code"}]}`)
			require.Equal(t, all, codes)
		}

		for _, pattern := range hostile {
			value := strings.ReplaceAll(pattern, "{t}", d.table)
			t.Run("filter "+value, func(t *testing.T) {
				for _, operator := range []string{"eq", "startsWith", "contains", "containsIgnoreCase"} {
					out := d.must(sqlpkg.FindRowsFunctionID, map[string]any{"where": map[string]any{"maker.name": map[string]any{operator: value}}})
					assert.Equal(t, 0, out["count"], operator)
				}
				untouched(t)
			})
			t.Run("name "+value, func(t *testing.T) {
				d.fails(sqlpkg.FindRowsFunctionID, map[string]any{"where": map[string]any{value: "x"}})
				d.fails(sqlpkg.FindRowsFunctionID, map[string]any{"select": []any{value}})
				d.fails(sqlpkg.FindRowsFunctionID, map[string]any{"sort": []any{map[string]any{"field": value}}})
				d.fails(sqlpkg.FindRowsFunctionID, map[string]any{"cursor": value})
				d.fails(sqlpkg.FindRowsFunctionID, map[string]any{"table": d.table + value})
				d.fails(sqlpkg.CreateTableFunctionID, map[string]any{"table": d.table + value})
				d.fails(sqlpkg.SaveRowsFunctionID, map[string]any{"table": d.table + value, "rows": []any{product("z", nil)}})
				untouched(t)
			})
		}

		// A value is stored and read back as it was written.
		for i, pattern := range hostile {
			value := strings.ReplaceAll(pattern, "{t}", d.table)
			d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{product(fmt.Sprintf("h%d", i), map[string]any{"maker.name": value})}})
			_, out := d.find(fmt.Sprintf(`{"where": {"code": "h%d"}}`, i))
			require.Equal(t, 1, out["count"])
			assert.Equal(t, value, out["rows"].([]any)[0].(map[string]any)["maker"].(map[string]any)["name"])
		}
	})
}

// TestDescribe_MySQLQueryKeepsTheRulesOfItsConnection covers the second MySQL client that describes a
// query: encryption, the block on the engine's own database, and statements it cannot describe.
func TestDescribe_MySQLQueryKeepsTheRulesOfItsConnection(t *testing.T) {
	dsn, ok := engines(t)[sqlpkg.DriverMySQL]
	if !ok {
		t.Skip("no MySQL server")
	}
	describe := func(dsn, query string) (*jsonschema.Schema, error) {
		pools := sqlpkg.NewPools()
		t.Cleanup(func() { _ = pools.Close() })
		return pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: sqlpkg.DriverMySQL, DSN: dsn, SQL: query})
	}

	for _, tls := range []string{"skip-verify", "preferred"} {
		schema, err := describe(dsn+sep(dsn)+"tls="+tls, "SELECT CAST(1 AS UNSIGNED) AS n, ? AS given")
		require.NoError(t, err, tls)
		assert.Equal(t, "integer", schema.Properties["n"].Type)
		assert.Contains(t, schema.Properties, "given")
	}
	_, err := describe(dsn+sep(dsn)+"tls=true", "SELECT 1 AS n")
	require.Error(t, err, "the certificate of the test server is not trusted")

	_, err = describe(dsn, "EXPLAIN SELECT 1")
	require.ErrorIs(t, err, sqlpkg.ErrNoColumns)

	sqlpkg.BlockInternalDatabases(dsn)
	t.Cleanup(func() { sqlpkg.BlockInternalDatabases() })
	_, err = describe(dsn, "SELECT 1 AS n")
	require.ErrorIs(t, err, sqlpkg.ErrInternalDatabase)
}
