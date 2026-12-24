package datamodel_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func compiled(t *testing.T, schema string) *datamodel.Compiled {
	t.Helper()
	model, err := datamodel.New("order", []byte(schema))
	require.NoError(t, err)
	c, err := datamodel.NewRegistry(nil).Compile(model)
	require.NoError(t, err)
	return c
}

const orderSchema = `{
	"type": "object", "required": ["number", "customer", "total"],
	"properties": {
		"number": {"type": "string", "maxLength": 20},
		"customer": {"$ref": "#/$defs/customer"},
		"total": {"type": "string", "pattern": "^-?[0-9]{1,10}(\\.[0-9]{1,2})?$"},
		"status": {"enum": ["open", "closed", null]},
		"delivery": {"type": "object", "required": ["city"], "properties": {"city": {"type": "string"}}},
		"tags": {"type": "array", "items": {"type": "string", "maxLength": 30}},
		"items": {"type": "array", "items": {"type": "object", "required": ["sku"],
			"properties": {"sku": {"type": "string"}, "quantity": {"type": "integer"}}}}
	},
	"$defs": {"customer": {"type": "object", "required": ["name"],
		"properties": {"name": {"type": "string"}, "active": {"type": ["boolean", "null"]}}}}
}`

func TestCompiled_TableKeepsTheOrderAndFlattens(t *testing.T) {
	table, err := compiled(t, orderSchema).Table()

	require.NoError(t, err)
	assert.Equal(t, []datamodel.Field{
		{Path: []string{"number"}, Type: "string", MaxLength: 20},
		{Path: []string{"customer", "name"}, Type: "string"},
		{Path: []string{"customer", "active"}, Type: "boolean", Nullable: true, AcceptsNull: true},
		{Path: []string{"total"}, Type: "string", Pattern: datamodel.DecimalPattern(10, 2)},
		{Path: []string{"status"}, Type: "string", MaxLength: 6, Nullable: true, AcceptsNull: true},
		{Path: []string{"delivery", "city"}, Type: "string", Nullable: true},
	}, table.Fields)
	assert.Equal(t, []datamodel.List{
		{Path: []string{"tags"}, Fields: []datamodel.Field{{Type: "string", MaxLength: 30}}},
		{Path: []string{"items"}, Fields: []datamodel.Field{
			{Path: []string{"sku"}, Type: "string"}, {Path: []string{"quantity"}, Type: "integer", Nullable: true},
		}},
	}, table.Lists)
}

func TestCompiled_TableRefusesWhatHasNoColumn(t *testing.T) {
	tests := map[string]struct{ properties, want string }{
		"no type":          {`{"a": {}}`, "a: it has no type"},
		"two types":        {`{"a": {"type": ["string", "integer"]}}`, "more than one type: string, integer"},
		"open object":      {`{"a": {"type": "object"}}`, "a is an object without properties"},
		"unknown items":    {`{"a": {"type": "array"}}`, "a does not say what its items are"},
		"list of lists":    {`{"a": {"type": "array", "items": {"type": "array"}}}`, "a is a list of lists"},
		"list in a list":   {`{"a": {"type": "array", "items": {"type": "object", "properties": {"b": {"type": "array", "items": {"type": "string"}}}}}}`, "a has the list b inside it"},
		"no fields":        {`{}`, "has no fields"},
		"refers to itself": {`{"a": {"$ref": "#"}}`, "nested more than 10 levels"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := compiled(t, `{"type": "object", "properties": `+tt.properties+`}`).Table()

			require.ErrorIs(t, err, datamodel.ErrNoTable)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestTable_Split(t *testing.T) {
	table, err := compiled(t, orderSchema).Table()
	require.NoError(t, err)

	values, lists, err := table.Split(map[string]any{
		"number": "A1", "customer": map[string]any{"name": "Ana"}, "total": "10.50",
		"tags": []any{"x", "y"}, "items": []any{map[string]any{"sku": "S", "quantity": 2}},
	})

	require.NoError(t, err)
	assert.Equal(t, []any{"A1", "Ana", nil, "10.50", nil, nil}, values)
	assert.Equal(t, [][][]any{{{"x"}, {"y"}}, {{"S", 2}}}, lists)
}

func TestTable_SplitRefusesFieldsWithoutAColumn(t *testing.T) {
	table, err := compiled(t, orderSchema).Table()
	require.NoError(t, err)

	for want, object := range map[string]map[string]any{
		"extra":         {"extra": 1},
		"customer.age":  {"customer": map[string]any{"age": 1}},
		"items.0.color": {"items": []any{map[string]any{"color": "red"}}},
	} {
		_, _, err := table.Split(object)

		assert.ErrorContains(t, err, want+" is not in the data model")
	}
}

func TestField_Decimal(t *testing.T) {
	for pattern, want := range map[string][2]int{
		datamodel.AnyDecimal:           {0, 0},
		datamodel.DecimalPattern(8, 2): {8, 2},
		datamodel.DecimalPattern(5, 0): {5, 0},
	} {
		whole, decimals, ok := datamodel.Field{Type: "string", Pattern: pattern}.Decimal()

		assert.True(t, ok, pattern)
		assert.Equal(t, want, [2]int{whole, decimals})
	}
	_, _, ok := datamodel.Field{Type: "string", Pattern: "^[0-9]{8}$"}.Decimal()
	assert.False(t, ok, "a code of digits is not a number")
}
