package datamodel_test

import (
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const problemsSchema = `{
	"type": "object",
	"required": ["customer", "items"],
	"properties": {
		"customer": {"$ref": "fuse://data-models/customer"},
		"status": {"type": "string", "enum": ["open", "paid"]},
		"urgent": {"type": "boolean"},
		"note": {"type": ["string", "null"]},
		"ship": {"anyOf": [{"$ref": "#/$defs/address"}, {"type": "null"}]},
		"labels": {"type": "object"},
		"free": {"type": "object", "properties": {"a": {}}, "additionalProperties": true},
		"items": {"type": "array", "items": {
			"type": "object",
			"required": ["sku", "quantity"],
			"properties": {"sku": {"type": "string"}, "quantity": {"type": "integer", "minimum": 1}, "price": {"type": "number"}}
		}}
	},
	"$defs": {"address": {"type": "object", "required": ["city"], "properties": {"city": {"type": "string"}}}}
}`

var orderModels = saved{
	"order":    problemsSchema,
	"customer": `{"allOf": [{"$ref": "fuse://data-models/person"}, {"properties": {"taxId": {"type": "string"}}}]}`,
	"person":   `{"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}}`,
}

func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal([]byte(text), &v))
	return v
}

func strict(t *testing.T, models saved, id string) *datamodel.Compiled {
	t.Helper()
	c, err := datamodel.NewRegistry(models).CompileStrict(&datamodel.Model{ID: id, Schema: json.RawMessage(models[id])})
	require.NoError(t, err)
	return c
}

func TestCheck_Strict(t *testing.T) {
	const item = `"items": [{"sku": "a", "quantity": 1}]`
	const customer = `"customer": {"name": "Ana", "taxId": "1"}`
	tests := []struct {
		name, data string
		want       []string
	}{
		{"good data", `{` + customer + `, "status": "open", "urgent": true, "note": null, "ship": {"city": "x"}, "items": [{"sku": "a", "quantity": 2, "price": 1.5}]}`, nil},
		{"null where it is allowed", `{` + customer + `, "ship": null, ` + item + `}`, nil},
		{"a whole number as a float", `{` + customer + `, "items": [{"sku": "a", "quantity": 2, "price": 3}]}`, nil},
		{"objects that list nothing, or say so, stay open", `{` + customer + `, "labels": {"x": 1}, "free": {"b": 1}, ` + item + `}`, nil},
		{"everything missing", `{}`, []string{"customer: is required", "items: is required"}},
		{"not an object", `[]`, []string{"must be an object, got a list"}},
		{"unknown fields at every level", `{"customer": {"name": "Ana", "vip": true}, "ship": {"city": "x", "zip": "1"}, "items": [{"sku": "a", "quantity": 1, "color": "red"}], "extra": 1}`,
			[]string{"customer.vip: is not a known field", "extra: is not a known field", "items.0.color: is not a known field", "ship.zip: is not a known field"}},
		{"wrong types, all of them", `{"customer": {"name": 5}, "status": "sent", "urgent": "true", "items": [{"sku": "a", "quantity": "10"}, {"sku": null, "quantity": 1.5}]}`,
			[]string{
				`customer.name: must be text, got the number 5`,
				`items.0.quantity: must be an integer, got the text "10"`,
				`items.1.quantity: must be an integer, got the number 1.5`,
				`items.1.sku: must be text, got null`,
				`status: must be one of "open", "paid", got the text "sent"`,
				`urgent: must be true or false, got the text "true"`,
			}},
		{"a limit", `{` + customer + `, "items": [{"sku": "a", "quantity": 0}]}`, []string{"items.0.quantity: must be at least 1"}},
	}
	model := strict(t, orderModels, "order")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := model.Check(decode(t, tt.data))

			var got []string
			for _, p := range problems {
				got = append(got, p.String())
			}
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestCheck_NotStrictLetsUnknownFieldsPass(t *testing.T) {
	model := load(t, orderModels, "order")

	problems := model.Check(decode(t, `{"customer": {"name": "Ana", "vip": true}, "items": [], "extra": 1}`))

	assert.Empty(t, problems)
}

func TestCompileStrict_Shapes(t *testing.T) {
	tests := []struct {
		name, schema, good, bad string
		want                    string
	}{
		{"one of several shapes", `{"oneOf": [{"type": "object", "required": ["a"], "properties": {"a": {"type": "string"}}}, {"type": "object", "required": ["b"], "properties": {"b": {"type": "string"}}}]}`,
			`{"a": "x"}`, `{"a": "x", "c": 1}`, "c: is not a known field"},
		{"a draft 7 reference", `{"$schema": "http://json-schema.org/draft-07/schema#", "type": "object", "properties": {"p": {"$ref": "#/definitions/p"}}, "definitions": {"p": {"type": "object", "properties": {"a": {}}}}}`,
			`{"p": {"a": 1}}`, `{"p": {"a": 1, "b": 2}}`, "p.b: is not a known field"},
		{"a schema that refers to itself", `{"type": "object", "properties": {"name": {"type": "string"}, "children": {"type": "array", "items": {"$ref": "#"}}}}`,
			`{"name": "a", "children": [{"name": "b", "children": []}]}`, `{"children": [{"children": [{"nam": "c"}]}]}`, "children.0.children.0.nam: is not a known field"},
		{"a name with odd characters", `{"type": "object", "properties": {"a/b ~#%": {"type": "integer"}}}`,
			`{"a/b ~#%": 1}`, `{"a/b ~#%": "1"}`, `a/b ~#%: must be an integer, got the text "1"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model := strict(t, saved{"m": tt.schema}, "m")

			assert.Empty(t, model.Check(decode(t, tt.good)))
			assert.Equal(t, tt.want, model.Check(decode(t, tt.bad)).Error())
		})
	}
}

func TestCheck_CapsTheNumberOfProblems(t *testing.T) {
	many := make(list, 1000)
	for i := range many {
		many[i] = "x"
	}
	model := strict(t, saved{"m": `{"type": "array", "items": {"type": "integer"}}`}, "m")

	assert.Len(t, model.Check(many), 50)
}

func TestFromText(t *testing.T) {
	model := strict(t, saved{"q": `{"type": "object", "properties": {
		"page": {"type": "integer"}, "min": {"type": ["number", "null"]}, "all": {"type": "boolean"}, "id": {"type": "string"},
		"tag": {"type": "array", "items": {"type": "string"}}, "n": {"type": "array", "items": {"type": "integer"}}}}`}, "q")

	got := model.FromText(map[string][]string{
		"page": {"2"}, "min": {"1.5"}, "all": {"true"}, "id": {"007"}, "tag": {"a"}, "n": {"1", "2"}, "other": {"x", "y"},
	})
	bad := model.FromText(map[string][]string{"page": {"two"}, "all": {"1"}, "id": {"a", "b"}})

	assert.Equal(t, obj{
		"page": 2.0, "min": 1.5, "all": true, "id": "007", "tag": list{"a"}, "n": list{1.0, 2.0}, "other": list{"x", "y"},
	}, got)
	assert.Equal(t, `all: must be true or false, got the text "1"; id: must be text, got a list; page: must be an integer, got the text "two"`, model.Check(bad).Error())
}
