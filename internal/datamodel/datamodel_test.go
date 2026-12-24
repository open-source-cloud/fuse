package datamodel_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	obj  = map[string]any
	list = []any
)

// saved is a Store over schema documents, by reference.
type saved map[string]string

func (s saved) Find(id string, version int) (*datamodel.Model, error) {
	doc, ok := s[datamodel.Reference{ID: id, Version: version}.String()]
	if !ok {
		return nil, datamodel.ErrNotFound
	}
	return &datamodel.Model{ID: id, Version: version, Schema: json.RawMessage(doc)}, nil
}

func load(t *testing.T, models saved, reference string) *datamodel.Compiled {
	t.Helper()
	c, err := datamodel.NewRegistry(models).Load(reference)
	require.NoError(t, err)
	return c
}

func TestParseReference(t *testing.T) {
	tests := []struct {
		in      string
		want    datamodel.Reference
		wantErr bool
	}{
		{in: "customer", want: datamodel.Reference{ID: "customer"}},
		{in: " sales.order-item_1@12 ", want: datamodel.Reference{ID: "sales.order-item_1", Version: 12}},
		{in: "", wantErr: true},
		{in: "Customer", wantErr: true},
		{in: "a/b", wantErr: true},
		{in: "customer@", wantErr: true},
		{in: "customer@0", wantErr: true},
		{in: "customer@latest", wantErr: true},
		{in: strings.Repeat("a", 129), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := datamodel.ParseReference(tt.in)

			if tt.wantErr {
				assert.ErrorIs(t, err, datamodel.ErrInvalidReference)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNew(t *testing.T) {
	m, err := datamodel.New("customer", json.RawMessage(`{ "title": "Customer", "description": "Who buys", "type": "object" }`))

	require.NoError(t, err)
	assert.Equal(t, "Customer", m.Title)
	assert.Equal(t, "Who buys", m.Description)
	assert.Equal(t, `{"title":"Customer","description":"Who buys","type":"object"}`, string(m.Schema))
}

func TestNew_Refuses(t *testing.T) {
	tests := []struct {
		name, id, schema string
		want             error
	}{
		{"a version in the name", "customer@2", `{}`, datamodel.ErrInvalidReference},
		{"a boolean schema", "customer", `true`, datamodel.ErrInvalidSchema},
		{"an empty body", "customer", ``, datamodel.ErrInvalidSchema},
		{"broken JSON", "customer", `{"type": `, datamodel.ErrInvalidSchema},
		{"a keyword of the wrong type", "customer", `{"required": "id"}`, datamodel.ErrInvalidSchema},
		{"a document that is too large", "customer", `{"title": "` + strings.Repeat("a", 1<<20) + `"}`, datamodel.ErrInvalidSchema},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := datamodel.New(tt.id, json.RawMessage(tt.schema))
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func TestSameSchema(t *testing.T) {
	a := json.RawMessage(`{"type":"object","maximum":9007199254740993}`)

	assert.True(t, datamodel.SameSchema(a, json.RawMessage(`{ "maximum": 9007199254740993, "type": "object" }`)))
	assert.False(t, datamodel.SameSchema(a, json.RawMessage(`{"type":"object","maximum":9007199254740992}`)))
}

func TestCompile_References(t *testing.T) {
	models := saved{
		"address":   `{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`,
		"address@1": `{"type":"object","properties":{"town":{"type":"string"}},"required":["town"]}`,
		"person":    `{"type":"object","properties":{"home":{"$ref":"fuse://data-models/address"}}}`,
		"pinned":    `{"type":"object","properties":{"home":{"$ref":"fuse://data-models/address@1"}}}`,
		"node":      `{"type":"object","properties":{"id":{"type":"integer"},"tree":{"$ref":"fuse://data-models/tree"}}}`,
		"tree":      `{"type":"object","properties":{"nodes":{"type":"array","items":{"$ref":"fuse://data-models/node"}}}}`,
	}

	assert.NoError(t, load(t, models, "person").Validate(obj{"home": obj{"city": "Rome"}}))
	assert.Error(t, load(t, models, "person").Validate(obj{"home": obj{"town": "Rome"}}))
	assert.NoError(t, load(t, models, "pinned").Validate(obj{"home": obj{"town": "Rome"}}))

	tree := load(t, models, "tree")
	assert.NoError(t, tree.Validate(obj{"nodes": list{obj{"id": 1, "tree": obj{"nodes": list{obj{"id": 2}}}}}}))
	shaped, err := tree.Shape(obj{"nodes": list{obj{"id": "1", "tree": obj{"nodes": list{obj{"id": "2"}}}}}})
	require.NoError(t, err)
	assert.Equal(t, obj{"nodes": list{obj{"id": int64(1), "tree": obj{"nodes": list{obj{"id": int64(2)}}}}}}, shaped)
}

func TestCompile_RefusesReferences(t *testing.T) {
	for name, ref := range map[string]string{
		"a model that is not saved": "fuse://data-models/missing",
		"another address":           "https://example.com/schema.json",
		"a file":                    "file:///etc/passwd",
		"a missing definition":      "#/$defs/missing",
	} {
		t.Run(name, func(t *testing.T) {
			model, err := datamodel.New("customer", json.RawMessage(`{"properties":{"a":{"$ref":"`+ref+`"}}}`))
			require.NoError(t, err)

			_, err = datamodel.NewRegistry(saved{}).Compile(model)

			assert.ErrorIs(t, err, datamodel.ErrInvalidSchema)
		})
	}
}

type brokenStore struct{}

func (brokenStore) Find(string, int) (*datamodel.Model, error) {
	return nil, errors.New("no connection")
}

func TestCompile_StoreFailureIsNotTheSchemasFault(t *testing.T) {
	model, err := datamodel.New("customer", json.RawMessage(`{"$ref":"fuse://data-models/address"}`))
	require.NoError(t, err)

	_, err = datamodel.NewRegistry(brokenStore{}).Compile(model)

	require.ErrorContains(t, err, "no connection")
	assert.NotErrorIs(t, err, datamodel.ErrInvalidSchema)
}

const customer = `{
	"type": "object",
	"required": ["id"],
	"properties": {
		"id": {"type": "integer"},
		"active": {"type": "boolean"},
		"score": {"type": ["number", "null"]},
		"code": {"type": "string"},
		"born": {"type": ["string", "null"], "format": "date"},
		"seen": {"type": "string", "format": "date-time"},
		"tags": {"type": "array", "items": {"type": "string"}},
		"extra": {"type": ["object", "array", "null"]},
		"lines": {"type": "array", "items": {"$ref": "#/$defs/line"}},
		"address": {"anyOf": [{"$ref": "#/$defs/address"}, {"type": "null"}]},
		"billing": {"$ref": "#/$defs/address"},
		"a.b": {"type": "integer"}
	},
	"$defs": {
		"line": {"type": "object", "properties": {"qty": {"type": "integer"}}},
		"address": {"type": "object", "required": ["city"], "properties": {"city": {"type": "string"}, "number": {"type": "integer"}}}
	}
}`

func TestShape(t *testing.T) {
	c := load(t, saved{"customer": customer}, "customer")
	tests := []struct {
		name string
		row  obj
		want obj
	}{
		{"numbers as true and false", obj{"active": int64(1)}, obj{"active": true}},
		{"a MySQL bit", obj{"active": "\x00"}, obj{"active": false}},
		{"text as numbers", obj{"score": "10.5"}, obj{"score": 10.5}},
		{"a large whole number stays exact", obj{"a.b": "9007199254740993"}, obj{"a.b": int64(9007199254740993)}},
		{"a number as text", obj{"code": int64(42)}, obj{"code": "42"}},
		{"empty text as null", obj{"score": " "}, obj{"score": nil}},
		{"a date column", obj{"born": "2026-12-24T00:00:00Z"}, obj{"born": "2026-12-24"}},
		{"a time without a zone", obj{"seen": "2026-12-24 10:30:00"}, obj{"seen": "2026-12-24T10:30:00Z"}},
		{"a time with a zone", obj{"seen": "2026-12-24T10:30:00-03:00"}, obj{"seen": "2026-12-24T10:30:00-03:00"}},
		{"JSON text as a list", obj{"tags": `["a","b"]`}, obj{"tags": list{"a", "b"}}},
		{"JSON text as an object", obj{"extra": `{"n":9007199254740993}`}, obj{"extra": obj{"n": int64(9007199254740993)}}},
		{"items of a list", obj{"lines": `[{"qty":"2"}]`}, obj{"lines": list{obj{"qty": int64(2)}}}},
		{"nested names", obj{"address.city": "Rome", "address.number": "7"}, obj{"address": obj{"city": "Rome", "number": int64(7)}}},
		{"nested names without a match, nullable", obj{"address.city": nil, "address.number": nil}, obj{"address": nil}},
		{"nested names without a match, optional", obj{"billing.city": nil}, obj{}},
		{"a property whose name has a dot", obj{"a.b": 1}, obj{"a.b": 1}},
		{"a column the model does not know", obj{"other": "x"}, obj{"other": "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.row["id"], tt.want["id"] = 1, 1

			got, err := c.Shape(tt.row)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestShape_Errors(t *testing.T) {
	c := load(t, saved{"customer": customer}, "customer")
	tests := []struct {
		name string
		row  obj
		want string
	}{
		{"a missing field", obj{}, "id"},
		{"text that is no number", obj{"id": "seven"}, `id: cannot read "seven" as integer`},
		{"a fraction as a whole number", obj{"id": 1.5}, `id: cannot read "1.5" as integer`},
		{"not a number", obj{"id": 1, "score": "NaN"}, "score"},
		{"two as true", obj{"id": 1, "active": 2}, `active: cannot read "2" as boolean`},
		{"a time in a date", obj{"id": 1, "born": "2026-12-24T10:00:00Z"}, "born"},
		{"a nested field", obj{"id": 1, "address.city": "Rome", "address.number": "x"}, `address.number: cannot read "x" as integer`},
		{"an item of a list", obj{"id": 1, "lines": `[{"qty":1},{"qty":"x"}]`}, `lines.1.qty`},
		{"a value and an object", obj{"id": 1, "billing": "x", "billing.city": "Rome"}, "cannot both be fields"},
		{"two JSON values", obj{"id": 1, "tags": `["a"] ["b"]`}, "tags"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.Shape(tt.row)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestShape_ReadsPropertiesOfAllOf(t *testing.T) {
	c := load(t, saved{
		"base":     `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`,
		"employee": `{"allOf":[{"$ref":"fuse://data-models/base"},{"properties":{"manager":{"type":"boolean"}}}]}`,
	}, "employee")

	got, err := c.Shape(obj{"id": "3", "manager": "t"})

	require.NoError(t, err)
	assert.Equal(t, obj{"id": int64(3), "manager": true}, got)
}
