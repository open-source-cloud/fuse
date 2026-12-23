package data_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/stretchr/testify/assert"
)

func TestSort(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"plain values", `{"items":[3,1,2]}`, `[1,2,3]`},
		{"accents", `{"items":["Zebra","Água","Bola","agua"]}`, `["agua","Água","Bola","Zebra"]`},
		{"descending, without a value last", `{"items":[{"n":1},{},{"n":3}],"by":"n","order":"desc"}`, `[{"n":3},{"n":1},{}]`},
		{"two fields", `{"items":[{"c":"b","n":1},{"c":"a","n":1},{"c":"a","n":2}],"by":["c",{"field":"n","order":"desc"}]}`,
			`[{"c":"a","n":2},{"c":"a","n":1},{"c":"b","n":1}]`},
		{"stable", `{"items":[{"k":1,"i":1},{"k":1,"i":2},{"k":0,"i":3}],"by":["k"]}`, `[{"k":0,"i":3},{"k":1,"i":1},{"k":1,"i":2}]`},
		{"nested and dates", `{"items":[{"a":{"d":"2026-02-01"}},{"a":{"d":"2026-01-10"}}],"by":["a.d"]}`, `[{"a":{"d":"2026-01-10"}},{"a":{"d":"2026-02-01"}}]`},
		{"mixed types", `{"items":["a",true,2,null,1]}`, `[1,2,"a",true,null]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.SortFunctionID, tt.input)["items"])
		})
	}
	assert.Contains(t, failJSON(t, data.SortFunctionID, `{"items":[],"by":[{"field":"a","order":"up"}]}`), "asc or desc")
	assert.Contains(t, failJSON(t, data.SortFunctionID, `{"items":[],"by":[{"name":"a"}]}`), "by[0]")
}

func TestUnique(t *testing.T) {
	out := runJSON(t, data.UniqueFunctionID, `{"items":[{"id":1,"v":"a"},{"id":2,"v":"b"},{"id":1,"v":"c"}],"by":["id"],"keep":"last"}`)
	assertJSON(t, `[{"id":2,"v":"b"},{"id":1,"v":"c"}]`, out["items"])
	assertJSON(t, `[{"id":1,"v":"a"}]`, out["duplicates"])

	out = runJSON(t, data.UniqueFunctionID, `{"items":[1,"1",1.0,{"a":1,"b":2},{"b":2,"a":1}]}`)
	assertJSON(t, `[1,"1",{"a":1,"b":2}]`, out["items"])
	assert.Equal(t, 2, out["duplicateCount"])
}

func TestAggregate(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"by group, exact decimals",
			`{"items":[{"c":"x","v":0.1},{"c":"y","v":5},{"c":"x","v":0.2}],"groupBy":["c"],"values":[{"op":"sum","field":"v","as":"total"},{"op":"count"}]}`,
			`[{"c":"x","total":0.3,"count":2},{"c":"y","total":5,"count":1}]`},
		{"every op",
			`{"items":[{"v":2},{"v":4},{"v":null},{"v":2}],"values":[{"op":"count"},{"op":"count","field":"v"},{"op":"countDistinct","field":"v"},{"op":"avg","field":"v"},{"op":"min","field":"v"},{"op":"max","field":"v"},{"op":"first","field":"v"},{"op":"last","field":"v"},{"op":"list","field":"v"}]}`,
			`[{"count":4,"count_v":3,"countDistinct_v":2,"avg_v":2.6666666666666665,"min_v":2,"max_v":4,"first_v":2,"last_v":2,"list_v":[2,4,2]}]`},
		{"dates", `{"items":[{"d":"2026-02-01"},{"d":"2025-12-31"}],"values":[{"op":"min","field":"d"}]}`, `[{"min_d":"2025-12-31"}]`},
		{"empty list", `{"items":[],"values":[{"op":"count"},{"op":"sum","field":"v"},{"op":"avg","field":"v"}]}`, `[{"count":0,"sum_v":0,"avg_v":null}]`},
		{"empty list with groups", `{"items":[],"groupBy":"c","values":[{"op":"count"}]}`, `[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.AggregateFunctionID, tt.input)["items"])
		})
	}
}

func TestAggregate_Errors(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"text is not added up", `{"items":[{"v":"12"}],"values":[{"op":"sum","field":"v"}]}`, "use convert first"},
		{"mixed types", `{"items":[{"v":1},{"v":"a"}],"values":[{"op":"max","field":"v"}]}`, "cannot compare"},
		{"unknown op", `{"items":[],"values":[{"op":"median","field":"v"}]}`, "unknown op"},
		{"repeated name", `{"items":[],"groupBy":["c"],"values":[{"op":"count","as":"c"}]}`, "already used"},
		{"no values", `{"items":[],"values":[]}`, "at least one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, failJSON(t, data.AggregateFunctionID, tt.input), tt.want)
		})
	}
}

func TestExplode(t *testing.T) {
	invoice := `"items":[{"id":7,"products":[{"id":1,"name":"nut"},{"id":2,"name":"bolt"}]},{"id":8,"products":[]}]`
	tests := []struct{ name, input, want string }{
		{"one item per entry", `{` + invoice + `,"field":"products","as":"product"}`,
			`[{"id":7,"product":{"id":1,"name":"nut"}},{"id":7,"product":{"id":2,"name":"bolt"}}]`},
		{"merged with a prefix", `{` + invoice + `,"field":"products","merge":true,"prefix":"product_","keepEmpty":true}`,
			`[{"id":7,"product_id":1,"product_name":"nut"},{"id":7,"product_id":2,"product_name":"bolt"},{"id":8}]`},
		{"nested list of values", `{"items":[{"a":{"tags":["x","y"],"b":1}}],"field":"a.tags","as":"tag"}`,
			`[{"a":{"b":1},"tag":"x"},{"a":{"b":1},"tag":"y"}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertJSON(t, tt.want, runJSON(t, data.ExplodeFunctionID, tt.input)["items"])
		})
	}
	assert.Contains(t, failJSON(t, data.ExplodeFunctionID, `{`+invoice+`,"field":"products","merge":true}`), "set prefix")
	assert.Contains(t, failJSON(t, data.ExplodeFunctionID, `{"items":[{"a":1}],"field":"a"}`), "must be a list")
}
