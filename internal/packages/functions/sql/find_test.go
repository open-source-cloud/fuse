package sql_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// find runs a query written as JSON and returns the codes of the rows it finds, and the output.
func (d *database) find(query string) (codes string, output map[string]any) {
	d.t.Helper()
	in := map[string]any{}
	require.NoError(d.t, json.Unmarshal([]byte(query), &in))
	output = d.must(sqlpkg.FindRowsFunctionID, in)
	rows := output["rows"].([]any)
	list := make([]string, 0, len(rows))
	for _, row := range rows {
		list = append(list, row.(map[string]any)["code"].(string))
	}
	return strings.Join(list, " "), output
}

func (d *database) withProducts() {
	d.t.Helper()
	d.must(sqlpkg.CreateTableFunctionID, nil)
	none := map[string]any{"rate": nil, "ratio": nil, "maker.name": nil, "maker.id": nil, "tags": []any{}, "prices": []any{}, "active": false, "stock": 9007199254740993}
	d.must(sqlpkg.SaveRowsFunctionID, map[string]any{"rows": []any{
		product("a1", nil),
		product("a2", map[string]any{"rate": "7", "stock": 5, "ratio": 1.5, "maker.name": "Bia", "tags": []any{"c"}, "validFrom": "2026-02-01"}),
		product("b%1", map[string]any{"rate": "0.05", "stock": 8, "maker.name": "ana_x", "prices": []any{map[string]any{"id": 7}}, "seen": "2026-12-25T00:00:00Z"}),
		product("c1", none),
	}})
}

func TestFindRows_Filters(t *testing.T) {
	tests := []struct{ where, want string }{
		{`{}`, "a1 a2 b%1 c1"},
		{`{"code": "a1"}`, "a1"},
		{`{"code": {"ne": "a1"}, "active": true}`, "a2 b%1"},
		{`{"code": {"in": ["a1", "c1", "x"]}}`, "a1 c1"},
		{`{"code": {"in": []}}`, ""},
		{`{"code": {"notIn": ["a1", "c1"]}}`, "a2 b%1"},
		{`{"code": {"startsWith": "a"}}`, "a1 a2"},
		{`{"code": {"endsWith": "1"}}`, "a1 b%1 c1"},
		{`{"code": {"contains": "%"}}`, "b%1"},
		{`{"maker": {"name": {"contains": "_"}}}`, "b%1"},
		{`{"maker.name": {"containsIgnoreCase": "ANA"}}`, "a1 b%1"},
		{`{"rate": {"gt": "7", "lte": 12.5}}`, "a1"},
		{`{"rate": {"lt": "7.00"}}`, "b%1"},
		{`{"rate": {"eq": "7.0"}}`, "a2"},
		{`{"rate": null}`, "c1"},
		{`{"rate": {"isNull": false}, "ratio": {"gte": 1}}`, "a2"},
		{`{"rate": {"ne": "7"}}`, "a1 b%1 c1"},
		{`{"rate": {"notIn": ["7"]}}`, "a1 b%1 c1"},
		{`{"not": {"rate": {"gt": "1"}}}`, "b%1 c1"},
		{`{"not": {"maker.name": {"startsWith": "Bi"}, "active": true}}`, "a1 b%1 c1"},
		{`{"weight": "0.1234567891"}`, "a1 a2 b%1 c1"},
		{`{"stock": "9007199254740993"}`, "c1"},
		{`{"stock": "9007199254740992"}`, ""},
		{`{"active": false}`, "c1"},
		{`{"validFrom": {"gt": "2026-01-01"}}`, "a2"},
		{`{"seen": {"gte": "2026-12-24T21:00:00-03:00"}}`, "b%1"},
		{`{"or": [{"code": "c1"}, {"and": [{"stock": {"gte": 5}}, {"stock": {"lt": 8}}]}]}`, "a2 c1"},
		{`{"tags": {"some": {"eq": "c"}}}`, "a2"},
		{`{"tags": {"some": "a"}, "prices": {"some": {"id": 7}}}`, "b%1"},
		{`{"not": {"tags": {"some": {"isNull": false}}}}`, "c1"},
		{`{"prices": {"some": {"id": 1, "note": null}}}`, ""},
		{`{"prices": {"some": {"or": [{"note": "x"}, {"id": 99}]}}}`, "a1 a2"},
		{`{"code": "' OR 1=1 --"}`, ""},
	}
	eachDatabase(t, func(t *testing.T, d *database) {
		d.withProducts()
		for _, tt := range tests {
			got, _ := d.find(`{"where": ` + tt.where + `}`)
			assert.Equal(t, tt.want, got, tt.where)
		}
	})
}

func TestFindRows_ReturnsObjectsOfTheModel(t *testing.T) {
	eachDatabase(t, func(t *testing.T, d *database) {
		d.withProducts()
		_, all := d.find(`{"total": true, "limit": 1}`)
		_, last := d.find(`{"where": {"code": "c1"}}`)
		_, some := d.find(`{"select": ["code", "maker", "prices"], "where": {"code": "b%1"}, "sort": [{"field": "rate"}]}`)

		assert.EqualValues(t, 4, all["total"])
		assert.Equal(t, 1, all["count"])
		rows := all["rows"].([]any)
		assertJSON(t, `{"code":"a1","validFrom":"2026-01-01","rate":"12.50","weight":"0.1234567891","active":true,"stock":3,"ratio":0.5,
			"seen":"2026-12-24T13:30:00Z","maker":{"name":"Ana","id":9},"tags":["a","b"],"prices":[{"id":1,"note":"x"},{"id":2,"note":null}]}`, rows[0])
		assertJSON(t, `{"code":"c1","validFrom":"2026-01-01","rate":null,"weight":"0.1234567891","active":false,"stock":9007199254740993,"ratio":null,
			"seen":"2026-12-24T13:30:00Z","tags":[],"prices":[]}`, last["rows"].([]any)[0])
		assertJSON(t, `{"code":"b%1","maker":{"name":"ana_x","id":9},"prices":[{"id":7,"note":null}]}`, some["rows"].([]any)[0])
	})
}

func assertJSON(t *testing.T, want string, got any) {
	t.Helper()
	text, err := json.Marshal(got)
	require.NoError(t, err)
	assert.JSONEq(t, want, string(text))
}

func TestFindRows_PagesFollowEachOther(t *testing.T) {
	sorts := map[string]string{
		`[]`:                                "a1 a2 b%1 c1",
		`[{"field": "code", "desc": true}]`: "c1 b%1 a2 a1",
		`[{"field": "rate"}]`:               "b%1 a2 a1 c1",
		`[{"field": "rate", "desc": true}]`: "a1 a2 b%1 c1",
		`[{"field": "active"}, {"field": "seen", "desc": true}, {"field": "ratio", "desc": true}]`: "c1 b%1 a2 a1",
		`[{"field": "stock", "desc": true}]`: "c1 b%1 a2 a1",
	}
	eachDatabase(t, func(t *testing.T, d *database) {
		d.withProducts()
		for sort, want := range sorts {
			var got []string
			cursor := ""
			for range 5 {
				codes, out := d.find(fmt.Sprintf(`{"limit": 1, "sort": %s, "cursor": %q}`, sort, cursor))
				got = append(got, codes)
				if cursor = out["nextCursor"].(string); cursor == "" {
					break
				}
			}
			assert.Equal(t, want, strings.Join(got, " "), sort)
		}
		_, first := d.find(`{"limit": 1}`)
		assert.Contains(t, d.fails(sqlpkg.FindRowsFunctionID, map[string]any{
			"cursor": first["nextCursor"], "sort": []any{map[string]any{"field": "rate"}},
		}), "another sort")
	})
}

func TestParseFindQuery_RefusesWhatItDoesNotKnow(t *testing.T) {
	for _, document := range []string{`{"filter": {}}`, `{"where": []}`, `{} {}`, `[]`, ``} {
		_, err := sqlpkg.ParseFindQuery([]byte(document))
		assert.ErrorIs(t, err, sqlpkg.ErrBadQuery, document)
	}
	q, err := sqlpkg.ParseFindQuery([]byte(`{"where": {"stock": 9007199254740993}}`))
	require.NoError(t, err)
	assert.Equal(t, int64(9007199254740993), q.Where["stock"])
}

func TestFindRows_NamesWhatIsWrong(t *testing.T) {
	deep := strings.Repeat(`{"not": `, 30) + `{"code": "a"}` + strings.Repeat(`}`, 30)
	many := `{"code": {"in": [` + strings.TrimSuffix(strings.Repeat(`"a",`, 5001), ",") + `]}}`
	tests := []struct{ query, want string }{
		{`{"where": {"cost": 1}}`, "unknown field cost. The fields are code, validFrom"},
		{`{"where": {"code` + "`" + `": 1}}`, "unknown field"},
		{`{"where": {"code": {"like": "a"}}}`, "unknown operator. Use eq"},
		{`{"where": {"code": {}}}`, "code has no condition"},
		{`{"where": {"stock": "many"}}`, `"many" as integer (field stock, operator eq)`},
		{`{"where": {"stock": {"contains": "1"}}}`, "only works on text"},
		{`{"where": {"validFrom": "yesterday"}}`, "as date"},
		{`{"where": {"rate": "1e5"}}`, "decimal number"},
		{`{"where": {"rate": {"gt": null}}}`, "null can only be compared"},
		{`{"where": {"active": {"gt": false}}}`, "no order"},
		{`{"where": {"or": []}}`, "or takes a list"},
		{`{"where": {"and": [{}]}}`, "each item of and"},
		{`{"where": {"not": {}}}`, "not takes an object"},
		{`{"where": {"tags": "a"}}`, `its filter is {"some": ...}`},
		{`{"where": ` + deep + `}`, "nested more than"},
		{`{"where": ` + many + `}`, "more than 5000 values"},
		{`{"select": ["cost"]}`, "select has the unknown field cost"},
		{`{"sort": [{"field": "tags"}]}`, "it is a list"},
		{`{"sort": [{"field": "code"}, {"field": "code"}]}`, "twice"},
		{`{"limit": 1001}`, "limit must be between"},
		{`{"cursor": "x"}`, "cursor must be"},
	}
	// The query is checked before the database is used, so none has to be there.
	d := newOfflineDatabase(t)
	for _, tt := range tests {
		in := map[string]any{}
		require.NoError(t, json.Unmarshal([]byte(tt.query), &in))
		assert.Contains(t, d.fails(sqlpkg.FindRowsFunctionID, in), tt.want, tt.query)
	}
}

func newOfflineDatabase(t *testing.T) *database {
	t.Helper()
	d := &database{t: t, driver: sqlpkg.DriverMySQL, dsn: mysqlDSN, key: []any{"code", "validFrom"}, table: "products", models: productModels()}
	d.pkg = sqlpkg.NewWithPools(sqlpkg.NewPools(), datamodel.NewRegistry(d.models), nil)
	return d
}
