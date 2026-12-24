package tablegraph_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/tablegraph"
)

const productSchema = `{"type": "object", "required": ["code", "rate"], "properties": {
	"code": {"type": "string", "maxLength": 8, "description": "The code of the product"},
	"rate": {"type": "string", "pattern": "^-?[0-9]{1,3}(\\.[0-9]{1,2})?$"},
	"stock": {"type": "integer"}, "active": {"type": ["boolean", "null"]}, "valid-from": {"type": "string", "format": "date"},
	"or": {"type": "string"},
	"maker": {"type": "object", "properties": {"name": {"type": "string"}, "preço": {"type": "number"}}},
	"tags": {"type": "array", "items": {"type": "string"}},
	"prices": {"type": "array", "items": {"type": "object", "required": ["amount"], "properties": {"amount": {"type": "integer"}, "note": {"type": "string"}}}}
}}`

// fakeTables records the queries and answers all with the same page.
type fakeTables struct {
	tables  []string
	queries []sqlpkg.FindQuery
	err     error
}

func (f *fakeTables) find(_ context.Context, table string, q sqlpkg.FindQuery) (*sqlpkg.Page, error) {
	f.tables, f.queries = append(f.tables, table), append(f.queries, q)
	if f.err != nil {
		return nil, f.err
	}
	total := int64(9007199254740993)
	return &sqlpkg.Page{NextCursor: "next", Total: &total, Rows: []any{map[string]any{
		"code": "a", "rate": "1.50", "stock": int64(9007199254740993), "active": nil, "valid-from": "2026-01-01",
		"maker": map[string]any{"name": "Ana", "preço": 1.5}, "tags": []any{"x"}, "prices": []any{map[string]any{"amount": int64(3)}},
	}}}, nil
}

func newSchema(t *testing.T, find tablegraph.Find, names ...string) *tablegraph.Schema {
	t.Helper()
	model, err := datamodel.New("product", json.RawMessage(productSchema))
	require.NoError(t, err)
	compiled, err := datamodel.NewRegistry(nil).Compile(model)
	require.NoError(t, err)
	table, err := compiled.Table()
	require.NoError(t, err)
	sources := make([]tablegraph.Source, len(names))
	for i, name := range names {
		sources[i] = tablegraph.Source{Name: name, Table: table}
	}
	schema, err := tablegraph.New(sources, find)
	require.NoError(t, err)
	return schema
}

func do(t *testing.T, s *tablegraph.Schema, query, variables string) (answer string, valid bool) {
	t.Helper()
	r := tablegraph.Request{Query: query}
	if variables != "" {
		require.NoError(t, json.Unmarshal([]byte(variables), &r.Variables))
	}
	result, valid := s.Do(t.Context(), r)
	text, err := json.Marshal(result)
	require.NoError(t, err)
	return string(text), valid
}

func TestSchema_AnswersWithTheFieldsAskedFor(t *testing.T) {
	tables := &fakeTables{}
	s := newSchema(t, tables.find, "sale-products")

	got, valid := do(t, s, `query { saleProducts { nextCursor total rows { ...main maker { name pre_o } tags prices { amount note } } } }
		fragment main on SaleProducts { code rate stock active valid_from }`, "")

	assert.True(t, valid)
	assert.JSONEq(t, `{"data":{"saleProducts":{"nextCursor":"next","total":9007199254740993,"rows":[{"code":"a","rate":"1.50","stock":9007199254740993,
		"active":null,"valid_from":"2026-01-01","maker":{"name":"Ana","pre_o":1.5},"tags":["x"],"prices":[{"amount":3,"note":null}]}]}}}`, got)
	assert.Equal(t, []string{"sale-products"}, tables.tables)
	assert.Equal(t, sqlpkg.FindQuery{Total: true, Select: []string{"code", "rate", "stock", "active", "valid-from", "maker.name", "maker.preço", "tags", "prices"}}, tables.queries[0])
}

func TestSchema_TurnsArgumentsIntoAQuery(t *testing.T) {
	tables := &fakeTables{}
	s := newSchema(t, tables.find, "products")

	inline, _ := do(t, s, `{ products(
		where: {rate: {gt: 5, lte: "7.5"}, maker: {pre_o: {lt: 2}}, or: [{valid_from: {eq: "2026-01-01"}}, {not: {tags: {some: {startsWith: "a"}}}}],
			prices: {some: {amount: {in: [1, 2]}}}, stock: {eq: 9007199254740993}},
		sort: [{field: maker_name, desc: true}, {field: valid_from}], limit: 5, cursor: "c") { total } }`, "")
	variables, _ := do(t, s, `query($w: ProductsWhere, $s: [ProductsSort!], $c: String) { products(where: $w, sort: $s, cursor: $c) { rows { code } } }`,
		`{"w": {"code": {"in": ["a", "b"]}, "active": {"isNull": true}}, "s": [{"field": "code"}], "c": null}`)

	require.NotContains(t, inline, "errors")
	require.NotContains(t, variables, "errors")
	require.Len(t, tables.queries, 2)
	where, err := json.Marshal(tables.queries[0].Where)
	require.NoError(t, err)
	assert.JSONEq(t, `{"rate":{"gt":"5","lte":"7.5"},"maker":{"preço":{"lt":2}},"or":[{"valid-from":{"eq":"2026-01-01"}},{"not":{"tags":{"some":{"startsWith":"a"}}}}],
		"prices":{"some":{"amount":{"in":["1","2"]}}},"stock":{"eq":"9007199254740993"}}`, string(where))
	assert.Equal(t, []sqlpkg.SortField{{Field: "maker.name", Desc: true}, {Field: "valid-from"}}, tables.queries[0].Sort)
	assert.Equal(t, 5, tables.queries[0].Limit)
	assert.Equal(t, "c", tables.queries[0].Cursor)
	assert.Equal(t, []string{"code"}, tables.queries[0].Select)
	assert.Equal(t, map[string]any{"code": map[string]any{"in": []any{"a", "b"}}, "active": map[string]any{"isNull": true}}, tables.queries[1].Where)
	assert.False(t, tables.queries[1].Total)
}

func TestSchema_RefusesBeforeReading(t *testing.T) {
	tables := &fakeTables{}
	s := newSchema(t, tables.find, "products")
	page := "{ rows { code } }"
	tests := []struct{ name, query, variables, want string }{
		{"not GraphQL", `{`, "", "Syntax Error"},
		{"unknown field", `{ products { rows { cost } } }`, "", "Cannot query field"},
		{"unknown operator", `{ products(where: {active: {gt: true}}) ` + page + ` }`, "", "gt"},
		{"a field called or", `{ products(where: {or: {eq: "a"}}) ` + page + ` }`, "", "or"},
		{"a write", `mutation { products ` + page + ` }`, "", "only queries"},
		{"no operation", `fragment a on Products { code }`, "", "never used"},
		{"null inside a variable", `query($w: ProductsWhere) { products(where: $w) ` + page + ` }`, `{"w": {"code": null}}`, "use isNull"},
		{"a null variable inside a filter", `query($c: String) { products(where: {code: {eq: $c, isNull: false}}) ` + page + ` }`, `{"c": null}`, "use isNull"},
		{"too many tables", `{ ` + aliases(11, "products "+page) + ` }`, "", "more than 10 tables"},
		{"too many tables in a fragment", `{ ...f } fragment f on Query { ` + aliases(11, "products "+page) + ` }`, "", "more than 10 tables"},
		{"too deep", strings.Repeat("{ a ", 60), "", "nested more than"},
		{"too long", `{ products ` + page + ` }` + strings.Repeat(" ", 20_000), "", "more than 20000 bytes"},
		{"types inside types", `{ __schema { types { fields { type { fields { type { fields { name } } } } } } } }`, "", "too many times"},
		{"fragments that grow", growingFragments(12), "", "more than 2000 fields"},
		{"fragments in a circle", `{ ...a } fragment a on Query { ...b } fragment b on Query { ...a }`, "", "contains itself"},
		{"an unused fragment in a circle", `{ products ` + page + ` } fragment a on Products { maker { ...b } } fragment b on ProductsMaker { ...b }`, "", "contains itself"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, valid := do(t, s, tt.query, tt.variables)
			assert.Contains(t, got, tt.want)
			assert.Contains(t, got, "errors")
			assert.False(t, valid)
		})
	}
	assert.Empty(t, tables.queries)
}

func TestSchema_ChecksALargeQueryQuickly(t *testing.T) {
	s := newSchema(t, (&fakeTables{}).find, "products")
	nested := "{ name }"
	for range 9 {
		nested = "{ ofType " + nested + " ofType " + nested + " }"
	}
	for name, query := range map[string]string{
		"one field many times":  `{ products { rows { ` + strings.Repeat("code ", 1900) + ` } } }`,
		"pairs inside of pairs": `{ __type(name: "Products") ` + nested + ` }`,
		"many lists":            `{ products(where: {code: {in: [` + strings.Repeat(`"a",`, 4000) + `]}}) { total } }`,
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			do(t, s, query, "")
			assert.Less(t, time.Since(start), 2*time.Second)
		})
	}
}

func aliases(n int, field string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString("a" + strings.Repeat("a", i) + ": " + field + " ")
	}
	return b.String()
}

// growingFragments makes a short query that doubles with each fragment.
func growingFragments(n int) string {
	var b strings.Builder
	b.WriteString("{ __schema { queryType { ...fa } } }")
	for i := range n {
		name := "f" + strings.Repeat("a", i+1)
		b.WriteString(" fragment " + name + " on __Type { x: ofType { ..." + name + "a } y: ofType { ..." + name + "a } }")
	}
	b.WriteString(" fragment f" + strings.Repeat("a", n+1) + " on __Type { name }")
	return b.String()
}

func TestSchema_AnObjectWithoutValuesIsStillThere(t *testing.T) {
	model, err := datamodel.New("place", json.RawMessage(`{"type":"object","required":["at"],"properties":{"at":{"type":"object","required":["x"],"properties":{"x":{"type":"integer"},"note":{"type":"string"}}}}}`))
	require.NoError(t, err)
	compiled, err := datamodel.NewRegistry(nil).Compile(model)
	require.NoError(t, err)
	table, err := compiled.Table()
	require.NoError(t, err)
	s, err := tablegraph.New([]tablegraph.Source{{Name: "places", Table: table}}, func(context.Context, string, sqlpkg.FindQuery) (*sqlpkg.Page, error) {
		return &sqlpkg.Page{Rows: []any{map[string]any{}}}, nil
	})
	require.NoError(t, err)

	got, _ := do(t, s, `{ places { rows { at { note } } } }`, "")

	assert.JSONEq(t, `{"data":{"places":{"rows":[{"at":{"note":null}}]}}}`, got)
}

func TestSchema_ErrorsHaveACode(t *testing.T) {
	tables := &fakeTables{err: &tablegraph.Error{Code: "INVALID_QUERY", Message: "limit must be between 1 and 1000"}}
	s := newSchema(t, tables.find, "products")

	got, valid := do(t, s, `{ products(limit: 0) { rows { code } } }`, "")

	assert.True(t, valid)
	assert.Contains(t, got, `"extensions":{"code":"INVALID_QUERY"}`)
	assert.Contains(t, got, `"path":["products"]`)
	assert.Equal(t, -1, tables.queries[0].Limit)
}

func TestSchema_IsReadByTools(t *testing.T) {
	// Tables whose names end up the same still have a field each.
	s := newSchema(t, (&fakeTables{}).find, "products", "pro-ducts", "proDucts", "2026", "date")

	got, valid := do(t, s, introspection, "")

	assert.True(t, valid)
	assert.NotContains(t, got, `"errors"`)
	for _, want := range []string{`"name":"products"`, `"name":"proDucts"`, `"name":"proDucts_"`, `"name":"_2026"`, `"name":"Date_"`, "The code of the product"} {
		assert.Contains(t, got, want)
	}
}

func TestNew_WithoutTables(t *testing.T) {
	_, err := tablegraph.New(nil, nil)
	assert.ErrorIs(t, err, tablegraph.ErrNoTables)
}

// introspection is the query GraphiQL and code generators send.
const introspection = `query IntrospectionQuery { __schema { queryType { name } mutationType { name } subscriptionType { name }
	types { ...FullType } directives { name description locations args { ...InputValue } } } }
fragment FullType on __Type { kind name description fields(includeDeprecated: true) { name description args { ...InputValue } type { ...TypeRef } isDeprecated deprecationReason }
	inputFields { ...InputValue } interfaces { ...TypeRef } enumValues(includeDeprecated: true) { name description isDeprecated deprecationReason } possibleTypes { ...TypeRef } }
fragment InputValue on __InputValue { name description type { ...TypeRef } defaultValue }
fragment TypeRef on __Type { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } } } } } }`
