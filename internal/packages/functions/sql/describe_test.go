package sql_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saved is a datamodel.Store over schema documents.
type saved map[string]json.RawMessage

func (s saved) Find(id string, _ int) (*datamodel.Model, error) {
	doc, ok := s[id]
	if !ok {
		return nil, datamodel.ErrNotFound
	}
	return &datamodel.Model{ID: id, Version: 1, Schema: doc}, nil
}

// fixture is a table with the column types of one engine and what they must become.
type fixture struct {
	create []string // %s is the table
	drop   []string
	schema string // properties of the table's model
	insert string
	row    string // the row as the model shapes it
}

var fixtures = map[string]fixture{
	sqlpkg.DriverMySQL: {
		create: []string{`CREATE TABLE %s (
			id BIGINT UNSIGNED PRIMARY KEY COMMENT 'Number of the order',
			name VARCHAR(80) NOT NULL, active TINYINT(1) NOT NULL, bits BIT(1) NOT NULL, small TINYINT NOT NULL,
			price DECIMAL(20,4) NOT NULL, ratio DOUBLE NULL, born DATE NULL, seen DATETIME(6) NOT NULL,
			kind ENUM('it''s','b') NULL, extra JSON NULL, note TEXT NULL
		) COMMENT='Orders'`},
		drop: []string{"DROP TABLE %s"},
		schema: `{
			"id": {"type": "integer", "minimum": 0, "description": "Number of the order"},
			"name": {"type": "string", "maxLength": 80},
			"active": {"type": "boolean"}, "bits": {"type": "boolean"}, "small": {"type": "integer"},
			"price": {"type": "string", "pattern": "^-?[0-9]{1,16}(\\.[0-9]{1,4})?$"},
			"ratio": {"type": ["number", "null"]},
			"born": {"type": ["string", "null"], "format": "date"},
			"seen": {"type": "string", "format": "date-time"},
			"kind": {"type": ["string", "null"], "enum": ["it's", "b", null]},
			"extra": {"type": ["object", "array", "null"]},
			"note": {"type": ["string", "null"]}
		}`,
		insert: `INSERT INTO %s VALUES (7, 'Ana', 1, b'0', 3, 1234567890123456.7891, 0.5, '2026-12-24', '2026-12-24 10:30:00', 'it''s', '{"a": [1]}', NULL)`,
		row: `{"id": 7, "name": "Ana", "active": true, "bits": false, "small": 3, "price": "1234567890123456.7891", "ratio": 0.5,
			"born": "2026-12-24", "seen": "2026-12-24T10:30:00Z", "kind": "it's", "extra": {"a": [1]}, "note": null}`,
	},
	sqlpkg.DriverPostgres: {
		create: []string{
			`CREATE TYPE %s_kind AS ENUM ('it''s', 'b')`,
			`CREATE DOMAIN %s_code AS VARCHAR(5) NOT NULL`,
			`CREATE TABLE %[1]s (
				id BIGINT PRIMARY KEY, code %[1]s_code, name VARCHAR(80) NOT NULL, active BOOLEAN NOT NULL,
				price NUMERIC(20,4) NOT NULL, ratio DOUBLE PRECISION, born DATE, seen TIMESTAMPTZ NOT NULL,
				kind %[1]s_kind, extra JSONB, tags TEXT[], numbers INT[] NOT NULL, ref UUID NOT NULL, note TEXT, gone INT
			)`,
			`ALTER TABLE %s DROP COLUMN gone`,
			`COMMENT ON TABLE %s IS 'Orders'`,
			`COMMENT ON COLUMN %s.id IS 'Number of the order'`,
		},
		drop: []string{"DROP TABLE %s", "DROP TYPE %s_kind", "DROP DOMAIN %s_code"},
		schema: `{
			"id": {"type": "integer", "description": "Number of the order"},
			"code": {"type": "string", "maxLength": 5},
			"name": {"type": "string", "maxLength": 80},
			"active": {"type": "boolean"},
			"price": {"type": "string", "pattern": "^-?[0-9]{1,16}(\\.[0-9]{1,4})?$"},
			"ratio": {"type": ["number", "null"]},
			"born": {"type": ["string", "null"], "format": "date"},
			"seen": {"type": "string", "format": "date-time"},
			"kind": {"type": ["string", "null"], "enum": ["it's", "b", null]},
			"extra": {"type": ["object", "array", "null"]},
			"tags": {"type": ["array", "null"], "items": {"type": ["string", "null"]}},
			"numbers": {"type": "array", "items": {"type": ["integer", "null"]}},
			"ref": {"type": "string", "format": "uuid"},
			"note": {"type": ["string", "null"]}
		}`,
		insert: `INSERT INTO %s VALUES (7, 'abc', 'Ana', true, 1234567890123456.7891, 0.5, '2026-12-24', '2026-12-24 10:30:00Z', 'it''s',
			'{"a": [1]}', '{"x,y",NULL}', '{1,2}', '6ba7b810-9dad-11d1-80b4-00c04fd430c8', NULL)`,
		row: `{"id": 7, "code": "abc", "name": "Ana", "active": true, "price": "1234567890123456.7891", "ratio": 0.5, "born": "2026-12-24",
			"seen": "2026-12-24T10:30:00Z", "kind": "it's", "extra": {"a": [1]}, "tags": ["x,y", null], "numbers": [1, 2],
			"ref": "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "note": null}`,
	},
}

// newTable creates the fixture's table with one row and returns its name and a way to run functions.
func newTable(t *testing.T, driver, dsn string, models saved) (table string, pools *sqlpkg.Pools, call func(fn, sql string, extra map[string]any) workflow.FunctionOutput) {
	t.Helper()
	pools = sqlpkg.NewPools()
	t.Cleanup(func() { _ = pools.Close() })
	pkg := sqlpkg.NewWithPools(pools, datamodel.NewRegistry(models), nil)
	call = func(fn, sql string, extra map[string]any) workflow.FunctionOutput {
		in := map[string]any{"driver": driver, "dsn": dsn, "sql": sql}
		for k, v := range extra {
			in[k] = v
		}
		return run(t, pkg, fn, in)
	}
	table = fmt.Sprintf("fuse_model_%d", time.Now().UnixNano())
	f := fixtures[driver]
	for _, statement := range append(append([]string{}, f.create...), f.insert) {
		out := call(sqlpkg.ExecFunctionID, fmt.Sprintf(statement, table), nil)
		require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	}
	t.Cleanup(func() {
		for _, statement := range f.drop {
			call(sqlpkg.ExecFunctionID, fmt.Sprintf(statement, table), nil)
		}
	})
	return table, pools, call
}

func TestDescribe_TableThenMapItsRows(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange
			models := saved{}
			table, pools, call := newTable(t, driver, dsn, models)

			// Act
			schema, err := pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, Table: table})
			require.NoError(t, err)
			models["order"], err = json.Marshal(schema)
			require.NoError(t, err)
			out := call(sqlpkg.QueryFunctionID, "SELECT * FROM "+table, map[string]any{"dataModel": "order"})

			// Assert
			assert.Equal(t, "Orders", schema.Description)
			assert.Len(t, schema.Required, len(schema.Properties))
			properties, err := json.Marshal(schema.Properties)
			require.NoError(t, err)
			assert.JSONEq(t, fixtures[driver].schema, string(properties))
			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			row, err := json.Marshal(out.Data["rows"].([]any)[0])
			require.NoError(t, err)
			assert.JSONEq(t, fixtures[driver].row, string(row))
		})
	}
}

func TestDescribe_QueryWithNestedNames(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			// Arrange
			models := saved{}
			table, pools, call := newTable(t, driver, dsn, models)
			quote := `"`
			if driver == sqlpkg.DriverMySQL {
				quote = "`"
			}
			query := "SELECT o.id, o.price, other.name AS " + quote + "buyer.name" + quote +
				" FROM " + table + " o LEFT JOIN " + table + " other ON other.id = o.id + " + placeholder(driver, 1) + " WHERE o.id = 7"

			// Act
			schema, err := pools.Describe(t.Context(), sqlpkg.DescribeRequest{Driver: driver, DSN: dsn, SQL: query, Args: []any{0}})
			require.NoError(t, err)
			models["order"], err = json.Marshal(schema)
			require.NoError(t, err)
			found := call(sqlpkg.QueryFunctionID, query, map[string]any{"dataModel": "order", "args": []any{0}})
			alone := call(sqlpkg.QueryFunctionID, query, map[string]any{"dataModel": "order", "args": []any{1}})

			// Assert
			require.Contains(t, schema.Properties, "buyer")
			assert.Equal(t, []string{"string", "null"}, schema.Properties["buyer"].Properties["name"].Types)
			require.Equal(t, workflow.FunctionSuccess, found.Status, found.Data)
			row := found.Data["rows"].([]any)[0].(map[string]any)
			assert.Equal(t, map[string]any{"name": "Ana"}, row["buyer"])
			assert.Equal(t, "1234567890123456.7891", row["price"])
			require.Equal(t, workflow.FunctionSuccess, alone.Status, alone.Data)
			assert.Equal(t, map[string]any{"name": nil}, alone.Data["rows"].([]any)[0].(map[string]any)["buyer"])
		})
	}
}

func TestQuery_RowThatDoesNotFitTheModel(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			models := saved{"order": json.RawMessage(`{"type":"object","properties":{"name":{"type":"integer"}}}`)}
			table, _, call := newTable(t, driver, dsn, models)

			wrong := call(sqlpkg.QueryFunctionID, "SELECT name FROM "+table, map[string]any{"dataModel": "order"})
			twice := call(sqlpkg.QueryFunctionID, "SELECT id, id FROM "+table, map[string]any{"dataModel": "order"})
			missing := call(sqlpkg.QueryFunctionID, "SELECT id FROM "+table, map[string]any{"dataModel": "nope"})

			assert.Equal(t, `row 1 does not fit the data model order: name: cannot read "Ana" as integer`, wrong.Data["error"])
			assert.Contains(t, twice.Data["error"], sqlpkg.ErrColumnNames.Error())
			assert.Contains(t, missing.Data["error"], datamodel.ErrNotFound.Error())
		})
	}
}

func TestDescribe_ErrorsOfADatabase(t *testing.T) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			pools := sqlpkg.NewPools()
			t.Cleanup(func() { _ = pools.Close() })
			describe := func(req sqlpkg.DescribeRequest) error {
				req.Driver, req.DSN = driver, dsn
				_, err := pools.Describe(t.Context(), req)
				return err
			}

			require.ErrorIs(t, describe(sqlpkg.DescribeRequest{Table: "no_such_table"}), sqlpkg.ErrTableNotFound)
			require.ErrorIs(t, describe(sqlpkg.DescribeRequest{SQL: "SELECT 1 AS a, 2 AS a"}), sqlpkg.ErrColumnNames)
			assert.Error(t, describe(sqlpkg.DescribeRequest{SQL: "SELECT broken FROM"}))
		})
	}
}

func TestDescribe_InputErrors(t *testing.T) {
	tests := []struct {
		name string
		req  sqlpkg.DescribeRequest
		want error
	}{
		{"neither table nor sql", sqlpkg.DescribeRequest{DSN: "x"}, sqlpkg.ErrTableOrSQL},
		{"both", sqlpkg.DescribeRequest{DSN: "x", Table: "t", SQL: "SELECT 1"}, sqlpkg.ErrTableOrSQL},
		{"a write", sqlpkg.DescribeRequest{DSN: "x", SQL: "DELETE FROM t"}, sqlpkg.ErrNotAQuery},
		{"a file", sqlpkg.DescribeRequest{DSN: "x", SQL: "SELECT 1 INTO OUTFILE '/tmp/x'"}, sqlpkg.ErrIntoFile},
		{"no dsn", sqlpkg.DescribeRequest{Table: "t"}, sqlpkg.ErrDSNRequired},
		{"a bad driver", sqlpkg.DescribeRequest{DSN: "x", Table: "t", Driver: "oracle"}, sqlpkg.ErrBadDriver},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := sqlpkg.NewPools().Describe(context.Background(), tt.req)
			assert.ErrorIs(t, err, tt.want)
		})
	}
}
