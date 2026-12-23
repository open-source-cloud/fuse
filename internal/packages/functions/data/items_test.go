package data_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
)

func TestMap(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"adds fields and keeps the others",
			`{"items":[{"price":10.5,"quantity":2}],"fields":{"total":"item.price * item.quantity","row":"index + 1"}}`,
			`[{"price":10.5,"quantity":2,"total":21,"row":1}]`},
		{"only the fields listed",
			`{"items":[{"name":"ana","age":3}],"keep":false,"fields":{"NAME":"upper(item.name)"}}`,
			`[{"NAME":"ANA"}]`},
		{"one expression per item",
			`{"items":[{"email":"a@x.com"},{"email":"b@x.com"}],"expression":"item.email"}`,
			`["a@x.com","b@x.com"]`},
		{"extra values",
			`{"items":[1,2],"values":{"rate":10},"expression":"item * values.rate"}`,
			`[10,20]`},
		{"missing nested field", `{"items":[{}],"expression":"item.a?.b ?? \"none\""}`, `["none"]`},
		{"empty list", `{"items":[],"expression":"item"}`, `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.MapFunctionID, tt.input)["items"])
		})
	}
}

func TestMap_ItemFails(t *testing.T) {
	input := `{"items":[{"n":1},{"n":"x"},{"n":3}],"expression":"item.n * 2"`

	assert.Contains(t, failJSON(t, data.MapFunctionID, input+`}`), "item 1:")

	out := runJSON(t, data.MapFunctionID, input+`,"onError":"skip"}`)
	assertJSON(t, `[2,6]`, out["items"])
	assert.Equal(t, 1, out["errorCount"])
	assert.Equal(t, 1, out["errors"].([]any)[0].(map[string]any)["index"])
}

func TestMap_InvalidInput(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"no items", `{"expression":"item"}`, "items is required"},
		{"items is an object", `{"items":{"a":1},"expression":"item"}`, "items must be a list, got an object"},
		{"nothing to compute", `{"items":[1]}`, "either expression or fields"},
		{"both", `{"items":[1],"expression":"1","fields":{"a":"1"}}`, "either expression or fields"},
		{"unknown variable", `{"items":[{}],"expression":"itme.a"}`, "itme"},
		{"bad onError", `{"items":[1],"expression":"1","onError":"ignore"}`, "onError must be one of"},
		{"fields of a plain value", `{"items":[1],"fields":{"a":"1"}}`, "must be an object to keep its fields"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, failJSON(t, data.MapFunctionID, tt.input), tt.want)
		})
	}
}

func TestMap_SecretIsRefused(t *testing.T) {
	got := failInput(t, data.MapFunctionID, obj{
		"items": list{obj{"token": secrets.NewSecretValue("hunter2")}}, "expression": "item.token",
	})
	assert.Contains(t, got, "secret")
	assert.NotContains(t, got, "hunter2")
}

func TestMap_AcceptsTypedLists(t *testing.T) {
	out := runInput(t, data.MapFunctionID, obj{
		"items": []map[string]any{{"n": int64(2)}}, "expression": "item.n + 1",
	})
	assertJSON(t, `[3]`, out.Data["items"])
}

func TestFilter(t *testing.T) {
	out := runJSON(t, data.FilterFunctionID,
		`{"items":[{"t":50},{"t":150}],"values":{"min":100},"expression":"item.t > values.min"}`)

	assertJSON(t, `[{"t":150}]`, out["items"])
	assertJSON(t, `[{"t":50}]`, out["rejected"])
	assert.Equal(t, 1, out["count"])
	assert.Equal(t, 1, out["rejectedCount"])
}

func TestFilter_ConditionIsNotBoolean(t *testing.T) {
	assert.Contains(t, failJSON(t, data.FilterFunctionID, `{"items":[{"a":1}],"expression":"item.a"}`), "true or false")
}

func TestTransform(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"fields", `{"data":{"orders":[{"v":1},{"v":2}]},"fields":{"n":"len(data.orders)","sum":"sum(data.orders, .v)"}}`, `{"n":2,"sum":3}`},
		{"group by a number", `{"data":[{"y":2025,"a":1},{"y":2026,"a":2}],"expression":"groupBy(data, .y)"}`, `{"2025":[{"y":2025,"a":1}],"2026":[{"y":2026,"a":2}]}`},
		{"unique objects", `{"data":[{"a":1},{"a":1},{"a":2}],"expression":"uniq(data)"}`, `[{"a":1},{"a":2}]`},
		{"unique, chained", `{"data":[{"a":1},{"a":1}],"expression":"data | map(.a) | uniq() | len()"}`, `1`},
		{"slice", `{"data":[1,2,3],"expression":"data[0:2]"}`, `[1,2]`},
		{"reduce", `{"data":[1,2,3],"expression":"reduce(data, #acc + #, 10)"}`, `16`},
		{"dates are text", `{"data":"2026-12-23","expression":"date(data)"}`, `"2026-12-23T00:00:00Z"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.TransformFunctionID, tt.input)["result"])
		})
	}
}

func TestPick(t *testing.T) {
	items := `"items":[{"id":1,"address":{"city":"Curitiba","zip":"80000"},"a.b":2}]`
	tests := []struct{ name, input, want string }{
		{"fields", `{` + items + `,"fields":["id","address.city","missing"]}`, `[{"id":1,"city":"Curitiba"}]`},
		{"fields renamed", `{` + items + `,"fields":["address.city"],"rename":{"address.city":"town"}}`, `[{"town":"Curitiba"}]`},
		{"name with a dot", `{` + items + `,"fields":["a.b"]}`, `[{"b":2}]`},
		{"omit nested", `{` + items + `,"omit":["address.zip","a.b"]}`, `[{"id":1,"address":{"city":"Curitiba"}}]`},
		{"rename only", `{"items":[{"a":1,"b":2}],"rename":{"a":"b","b":"a"}}`, `[{"a":2,"b":1}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.PickFunctionID, tt.input)["items"])
		})
	}
	assert.Contains(t, failJSON(t, data.PickFunctionID, `{"items":[],"fields":["a.name","b.name"]}`), "use rename")
	assert.Contains(t, failJSON(t, data.PickFunctionID, `{"items":[{"a":1,"b":2}],"rename":{"a":"b"}}`), "overwrite")
}
