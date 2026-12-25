package sql

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

func fuzzedTable(tb testing.TB, mysql bool) *modelTable {
	tb.Helper()
	model, err := datamodel.New("people", json.RawMessage(`{"type":"object","required":["code"],"properties":{
		"code":{"type":"string","maxLength":20},"name":{"type":"string","maxLength":100},"age":{"type":"integer"}}}`))
	require.NoError(tb, err)
	compiled, err := datamodel.NewRegistry(nil).Compile(model)
	require.NoError(tb, err)
	layout, err := newLayout(mysql, "people", compiled, []string{"code"})
	require.NoError(tb, err)
	return &modelTable{layout: layout, model: compiled}
}

// The filter of a reader comes from outside, as a webhook or the API passes it on. Its values may only
// travel as arguments, and its names only be those of the data model.
func FuzzFind_anyFilter_neverChangesTheStatement(f *testing.F) {
	f.Add("name", "eq", "Ana")
	f.Add("name", "contains", "'; DROP TABLE people; --")
	f.Add("name\" = '' OR 1=1 --", "eq", "x")
	f.Add("name` = '' OR 1=1 --", "startsWith", "%_\\")
	f.Add("name", "eq) OR (1=1", "x")
	tables := []*modelTable{fuzzedTable(f, true), fuzzedTable(f, false)}
	f.Fuzz(func(t *testing.T, field, operator, value string) {
		for _, table := range tables {
			read := func(value string) (string, error) {
				q := FindQuery{Where: map[string]any{field: map[string]any{operator: value}}, Sort: []SortField{{Field: field}}}
				finder := &finder{modelTable: table, query: q, columns: table.columns}
				if err := finder.prepare(); err != nil {
					return "", err
				}
				rows, err := finder.rowsStatement(t.Context())
				if err != nil {
					return "", err
				}
				return rows.sql.String(), nil
			}
			text, err := read(value)
			if err != nil {
				continue
			}
			plain, err := read("x")
			if err != nil {
				plain, err = read("1") // a number
			}
			require.NoError(t, err)
			assert.Equal(t, plain, text)
			assert.Contains(t, []string{"code", "name", "age"}, field)
		}
	})
}
