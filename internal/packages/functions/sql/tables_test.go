package sql_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const productProperties = `
	"code": {"type": "string", "maxLength": 10},
	"validFrom": {"type": "string", "format": "date"},
	"rate": {"type": ["string", "null"], "pattern": "^-?[0-9]{1,3}(\\.[0-9]{1,2})?$"},
	"weight": {"type": "string", "pattern": "^-?[0-9]+(\\.[0-9]+)?$"},
	"active": {"type": "boolean"}, "stock": {"type": "integer"}, "ratio": {"type": ["number", "null"]},
	"seen": {"type": "string", "format": "date-time"},
	"maker": {"type": ["object", "null"], "required": ["name"], "properties": {"name": {"type": "string"}, "id": {"type": "integer"}}},
	"tags": {"type": "array", "items": {"type": "string", "maxLength": 20}},
	"prices": {"type": "array", "items": {"type": "object", "required": ["id"], "properties": {"id": {"type": "integer"}, "note": {"type": ["string", "null"]}}}}`

const productRequired = `"type": "object", "required": ["code", "validFrom", "active", "weight"]`

func product(code string, changes map[string]any) map[string]any {
	row := map[string]any{
		"code": code, "validFrom": "2026-01-01", "rate": "12.50", "weight": "0.1234567891", "active": true, "stock": 3, "ratio": 0.5,
		"seen": "2026-12-24T10:30:00-03:00", "maker.name": "Ana", "maker.id": 9,
		"tags": []any{"a", "b"}, "prices": []any{map[string]any{"id": 1, "note": "x"}, map[string]any{"id": 2}},
	}
	for name, v := range changes {
		row[name] = v
	}
	return row
}

// database runs the sql functions on one engine, on tables that are dropped at the end.
type database struct {
	t           *testing.T
	driver, dsn string
	models      saved
	pkg         *workflow.Package
	files       *files.Store
	table       string
	key         []any
}

func productModels() saved {
	return saved{"product": json.RawMessage(`{` + productRequired + `, "properties": {` + productProperties + `}}`)}
}

func newDatabase(t *testing.T, driver, dsn string) *database {
	t.Helper()
	pools := sqlpkg.NewPools()
	d := &database{t: t, driver: driver, dsn: dsn, key: []any{"code", "validFrom"}, table: fmt.Sprintf("Fuse_t%d", time.Now().UnixNano()),
		models: productModels(), files: files.New(objectstore.NewMemoryObjectStore())}
	d.pkg = sqlpkg.NewWithPools(pools, datamodel.NewRegistry(d.models), d.files)
	t.Cleanup(func() {
		for _, suffix := range []string{"_tags", "_prices", "_colors", ""} {
			d.call(sqlpkg.ExecFunctionID, map[string]any{"sql": "DROP TABLE IF EXISTS " + d.quoted(suffix)})
		}
		_ = pools.Close()
	})
	return d
}

func (d *database) quoted(suffix string) string {
	if d.driver == sqlpkg.DriverMySQL {
		return "`" + d.table + suffix + "`"
	}
	return `"` + d.table + suffix + `"`
}

func (d *database) call(fn string, in map[string]any) workflow.FunctionOutput {
	d.t.Helper()
	all := map[string]any{"driver": d.driver, "dsn": d.dsn, "table": d.table, "dataModel": "product", "key": d.key}
	if fn == sqlpkg.QueryFunctionID || fn == sqlpkg.ExecFunctionID {
		all = map[string]any{"driver": d.driver, "dsn": d.dsn}
	}
	for k, v := range in {
		all[k] = v
	}
	return run(d.t, d.pkg, fn, all)
}

func (d *database) must(fn string, in map[string]any) map[string]any {
	d.t.Helper()
	out := d.call(fn, in)
	require.Equal(d.t, workflow.FunctionSuccess, out.Status, out.Data)
	return out.Data
}

func (d *database) fails(fn string, in map[string]any) string {
	d.t.Helper()
	out := d.call(fn, in)
	require.Equal(d.t, workflow.FunctionError, out.Status, out.Data)
	return fmt.Sprint(out.Data["error"])
}

func (d *database) rows(suffix, columns, order string) string {
	d.t.Helper()
	data := d.must(sqlpkg.QueryFunctionID, map[string]any{"sql": "SELECT " + columns + " FROM " + d.quoted(suffix) + " ORDER BY " + order})
	rows := data["rows"].([]any)
	list := make([]string, 0, len(rows))
	for _, row := range rows {
		values := ""
		for _, name := range data["columns"].([]string) {
			values += fmt.Sprintf("%v|", row.(map[string]any)[name])
		}
		list = append(list, values)
	}
	return fmt.Sprint(list)
}

func eachDatabase(t *testing.T, test func(t *testing.T, d *database)) {
	for driver, dsn := range engines(t) {
		t.Run(driver, func(t *testing.T) {
			test(t, newDatabase(t, driver, dsn))
		})
	}
}

func TestSaveRows_InsertsThenUpdatesByKey(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		created := d.must(sqlpkg.CreateTableFunctionID, nil)
		assert.Equal(t, true, created["created"])
		assert.Len(t, created["statements"], 3)
		again := d.must(sqlpkg.CreateTableFunctionID, nil)
		assert.Equal(t, false, again["created"])
		assert.Empty(t, again["statements"])
		assert.Empty(t, again["changes"])

		first := d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{
			product("a", nil), product("A", nil), product("á", map[string]any{"maker.name": nil, "maker.id": nil, "tags": []any{}, "prices": []any{}, "rate": nil}),
		}})
		assert.Equal(t, 3, first["count"])
		d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{
			product("a", map[string]any{"stock": 7, "tags": []any{"c"}, "prices": []any{}}),
			product("a", map[string]any{"validFrom": "2026-02-01"}),
		}})

		assert.Equal(t, "[7|12.50|Ana|9| 3|12.50|Ana|9| 3|12.50|Ana|9| 3|<nil>|<nil>|<nil>|]", d.rows("",
			"stock, rate, maker_name, maker_id", "CASE code WHEN 'a' THEN 1 WHEN 'A' THEN 2 ELSE 3 END, "+d.dateColumn()))
		assert.Equal(t, "[0|a| 0|a| 0|c| 1|b| 1|b|]", d.rows("_tags", "position, value", "position, value"))
		assert.Equal(t, "[0|1|x| 0|1|x| 1|2|<nil>| 1|2|<nil>|]", d.rows("_prices", "position, id_, note", "position, id"))
	})
}

func (d *database) dateColumn() string {
	if d.driver == sqlpkg.DriverMySQL {
		return "`validFrom`"
	}
	return `"validFrom"`
}

func TestSaveRows_WritesNothingWhenOneRowIsWrong(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)

		tests := map[string]map[string]any{
			"row 2 does not fit the data model product: stock": product("b", map[string]any{"stock": "many"}),
			"color is not in the data model":                   product("b", map[string]any{"color": "red"}),
			"two rows have the same key: rows 1 and 2":         product("a", nil),
		}
		for want, second := range tests {
			assert.Contains(t, d.fails(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{product("a", nil), second}}), want)
		}

		assert.Equal(t, "[]", d.rows("", "code", "code"))
	})
}

func TestSaveRows_ManyRows(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		rows := make([]any, 1201)
		for i := range rows {
			rows[i] = product(fmt.Sprint(i), nil)
		}

		d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": rows})
		d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": rows})

		assert.Equal(t, "[1201|]", d.rows("", "COUNT(*) AS n", "n"))
		assert.Equal(t, "[2402|1201|]", d.rows("_tags", "COUNT(*) AS n, COUNT(DISTINCT "+d.ref("_id")+") AS p", "n"))
	})
}

func (d *database) ref(suffix string) string {
	return d.quoted(suffix)
}

func TestCreateTable_WhenTheModelChanges(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{product("a", nil)}})
		d.models["product"] = json.RawMessage(`{` + productRequired + `, "properties": {` + productProperties +
			`, "unit": {"type": "string", "maxLength": 5}, "colors": {"type": "array", "items": {"type": "string"}}}}`)

		assert.Contains(t, d.fails(sqlpkg.CreateTableFunctionID, nil), "no column "+d.table+".unit; no table "+d.table+"_colors")
		plan := d.must(sqlpkg.CreateTableFunctionID, map[string]any{"dryRun": true})
		assert.Len(t, plan["statements"], 2)
		d.must(sqlpkg.CreateTableFunctionID, map[string]any{"onChange": "add"})
		d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{product("a", map[string]any{"unit": "kg", "colors": []any{"red"}})}})

		assert.Equal(t, "[a|kg|]", d.rows("", "code, unit", "code"))
		assert.Equal(t, "[red|]", d.rows("_colors", "value", "value"))
	})
}

func TestCreateTable_NeverChangesAColumn(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		d.models["product"] = json.RawMessage(`{"type": "object", "required": ["code", "validFrom"], "properties": {
			"code": {"type": "string", "maxLength": 12}, "validFrom": {"type": "string", "format": "date"}, "stock": {"type": "boolean"}}}`)

		got := d.fails(sqlpkg.CreateTableFunctionID, map[string]any{"onChange": "add"})

		assert.Contains(t, got, "code holds 10 characters and the model allows more")
		assert.Contains(t, got, "stock is integer and the model asks for boolean")
	})
}

func TestSaveRows_NeedsAUniqueIndexOnTheKey(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.must(sqlpkg.CreateTableFunctionID, nil)
		d.key = []any{"code"}

		assert.Contains(t, d.fails(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{product("a", nil)}}), sqlpkg.ErrNoUniqueKey.Error())
	})
}

func TestSaveRows_ModelWithItsOwnID(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.key = []any{"id"}
		d.models["product"] = json.RawMessage(`{"type": "object", "required": ["id"], "properties": {
			"id": {"type": "integer"}, "tags": {"type": "array", "items": {"type": "string"}}}}`)
		d.must(sqlpkg.CreateTableFunctionID, nil)

		for range 2 {
			d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{map[string]any{"id": "42", "tags": []any{"x"}}}})
		}

		assert.Equal(t, "[42|]", d.rows("", "id", "id"))
		assert.Equal(t, "[42|x|]", d.rows("_tags", d.ref("_id")+", value", "value"))
	})
}

func TestTables_InputErrors(t *testing.T) {
	models := saved{
		"product": json.RawMessage(`{` + productRequired + `, "properties": {` + productProperties + `}}`),
		"twins":   json.RawMessage(`{"type": "object", "required": ["a_b"], "properties": {"a_b": {"type": "integer"}, "a": {"type": "object", "properties": {"b": {"type": "integer"}}}}}`),
	}
	pkg := sqlpkg.NewWithPools(sqlpkg.NewPools(), datamodel.NewRegistry(models), nil)
	tests := map[string]map[string]any{
		"dataModel is required":               {"dataModel": ""},
		"data model not found":                {"dataModel": "other"},
		sqlpkg.ErrReadOnly.Error():            {"readOnly": true},
		sqlpkg.ErrBadTable.Error():            {"table": "a; drop table b"},
		sqlpkg.ErrBadOnChange.Error():         {"onChange": "drop"},
		sqlpkg.ErrBadKey.Error() + `: "none"`: {"key": []any{"none"}},
		"rate must be required":               {"key": []any{"rate"}},
		"would both be the column a_b":        {"dataModel": "twins", "key": []any{"a_b"}},
		sqlpkg.ErrDSNRequired.Error():         {"dsn": ""},
	}
	for want, change := range tests {
		t.Run(want, func(t *testing.T) {
			in := map[string]any{"driver": "mysql", "dsn": mysqlDSN, "table": "t", "dataModel": "product", "key": []any{"code"}}
			for k, v := range change {
				in[k] = v
			}

			out := run(t, pkg, sqlpkg.CreateTableFunctionID, in)

			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], want)
		})
	}
}
