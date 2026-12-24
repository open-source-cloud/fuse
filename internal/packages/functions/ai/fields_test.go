package ai

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// orderFields is a nested field list: an object, a list of objects and a list of texts.
func orderFields() []any {
	return []any{
		map[string]any{"name": "currency", "enum": []any{"BRL", "USD"}, "required": true},
		map[string]any{"name": "issued", "format": "date"},
		map[string]any{"name": "tags", "type": "array", "items": "string"},
		map[string]any{"name": "buyer", "type": "object", "fields": []any{
			map[string]any{"name": "name", "required": true},
		}},
		map[string]any{"name": "lines", "type": "array", "required": true, "fields": []any{
			map[string]any{"name": "sku", "required": true},
			map[string]any{"name": "price", "format": "decimal", "required": true},
		}},
	}
}

func parseFields(t *testing.T, raw []any) ([]field, error) {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(map[string]any{"fields": raw})
	require.NoError(t, err)
	return parseFieldList(input, "fields")
}

func nestedFields(depth int) []any {
	f := map[string]any{"name": "leaf"}
	for range depth - 1 {
		f = map[string]any{"name": "level", "type": "object", "fields": []any{f}}
	}
	return []any{f}
}

func TestParseFieldList_Nested(t *testing.T) {
	tests := []struct {
		name    string
		fields  []any
		wantErr string
	}{
		{name: "nested", fields: orderFields()},
		{name: "deepest allowed", fields: nestedFields(maxFieldDepth)},
		{name: "too deep", fields: nestedFields(maxFieldDepth + 1), wantErr: "nested deeper"},
		{name: "fields of a text", fields: []any{map[string]any{"name": "a", "fields": orderFields()}}, wantErr: "not object or array"},
		{name: "items of a text", fields: []any{map[string]any{"name": "a", "items": "int"}}, wantErr: "not array"},
		{name: "items and fields", fields: []any{map[string]any{"name": "a", "type": "array", "items": "int", "fields": orderFields()}}, wantErr: "both items and fields"},
		{name: "unknown items", fields: []any{map[string]any{"name": "a", "type": "array", "items": "money"}}, wantErr: "unknown items type"},
		{name: "enum of a number", fields: []any{map[string]any{"name": "a", "type": "int", "enum": []any{"1"}}}, wantErr: "is not text"},
		{name: "unknown format", fields: []any{map[string]any{"name": "a", "format": "cpf"}}, wantErr: "unknown format"},
		{name: "nested duplicate", fields: []any{map[string]any{"name": "a", "type": "object", "fields": []any{map[string]any{"name": "b"}, map[string]any{"name": "b"}}}}, wantErr: `fields.a has field "b" twice`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseFields(t, tt.fields)

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, errSchemaInvalid)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestFieldsToJSONSchema(t *testing.T) {
	fields, err := parseFields(t, orderFields())
	require.NoError(t, err)

	schema := fieldsToJSONSchema(fields)

	assert.Equal(t, []string{"currency", "lines"}, schema["required"])
	properties := schema["properties"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "string", "enum": []string{"BRL", "USD"}}, properties["currency"])
	assert.Equal(t, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, properties["tags"])
	assert.Equal(t, "object", properties["buyer"].(map[string]any)["type"])
	line := properties["lines"].(map[string]any)["items"].(map[string]any)
	assert.Equal(t, []string{"price", "sku"}, line["required"])
	assert.Contains(t, line["properties"].(map[string]any)["price"].(map[string]any)["description"], "1234.50")
}

func TestValidateFields_Nested(t *testing.T) {
	line := func(price any) []any { return []any{map[string]any{"sku": "A1", "price": price}} }
	tests := []struct {
		name    string
		obj     map[string]any
		wantErr string
	}{
		{name: "valid", obj: map[string]any{"currency": "BRL", "issued": "2026-12-23", "tags": []any{"x"}, "buyer": map[string]any{"name": "Ana"}, "lines": line("10.50")}},
		{name: "nulls in optional fields", obj: map[string]any{"currency": "BRL", "issued": nil, "buyer": nil, "lines": []any{}}},
		{name: "enum", obj: map[string]any{"currency": "EUR", "lines": line("1")}, wantErr: `"currency" must be one of BRL, USD`},
		{name: "date", obj: map[string]any{"currency": "BRL", "issued": "23/12/2026", "lines": line("1")}, wantErr: `"issued" is not valid`},
		{name: "decimal with a comma", obj: map[string]any{"currency": "BRL", "lines": line("1.234,50")}, wantErr: `"lines[0].price" is not valid`},
		{name: "decimal as a number", obj: map[string]any{"currency": "BRL", "lines": line(10.5)}, wantErr: `"lines[0].price" has wrong type`},
		{name: "missing nested field", obj: map[string]any{"currency": "BRL", "lines": line("1"), "buyer": map[string]any{}}, wantErr: `missing required field "buyer.name"`},
		{name: "item of the wrong type", obj: map[string]any{"currency": "BRL", "lines": line("1"), "tags": []any{"x", 1.0}}, wantErr: `"tags[1]" has wrong type`},
		{name: "text where an object goes", obj: map[string]any{"currency": "BRL", "lines": []any{"A1"}}, wantErr: `"lines[0]" has wrong type`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fields, err := parseFields(t, orderFields())
			require.NoError(t, err)

			err = validateFields(tt.obj, fields, "")

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestValidateFields_EnumTakesTheConfiguredSpelling(t *testing.T) {
	fields, err := parseFields(t, []any{map[string]any{"name": "currency", "enum": []any{"BRL"}}})
	require.NoError(t, err)
	obj := map[string]any{"currency": " brl"}

	require.NoError(t, validateFields(obj, fields, ""))

	assert.Equal(t, "BRL", obj["currency"])
}

func TestExtract_NestedFieldsAndNulls(t *testing.T) {
	m := &fakeModel{replies: respond(`{"currency":"BRL","issued":null,"lines":[{"sku":"A1","price":"10.50","note":null}]}`)}

	_, out := runDataFn(t, makeExtractFunction, m, map[string]any{"input": "one A1 for 10,50", "fields": orderFields()})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{"currency": "BRL", "lines": []any{map[string]any{"sku": "A1", "price": "10.50"}}}, out.Data["output"])
}
