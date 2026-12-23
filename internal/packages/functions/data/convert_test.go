package data_test

import (
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConvert(t *testing.T) {
	tests := []struct{ name, value, spec, want string }{
		{"number", `"1234.5"`, `"type":"number"`, `1234.5`},
		{"number with thousands", `"1,234,567.89"`, `"type":"number"`, `1234567.89`},
		{"Brazilian money", `"R$ 1.234,56"`, `"type":"number","decimal":","`, `1234.56`},
		{"negative money", `"-R$ 5,10"`, `"type":"number","decimal":","`, `-5.1`},
		{"number stays", `2.5`, `"type":"number"`, `2.5`},
		{"whole number", `"42"`, `"type":"int"`, `42`},
		{"whole number written as decimal", `3.0`, `"type":"int"`, `3`},
		{"text from a number", `80010000`, `"type":"string"`, `"80010000"`},
		{"bool", `"Sim"`, `"type":"bool"`, `true`},
		{"date", `"23/12/2026"`, `"type":"date","format":"DD/MM/YYYY"`, `"2026-12-23"`},
		{"datetime in a timezone", `"23/12/2026 18:05"`, `"type":"datetime","format":"DD/MM/YYYY HH:mm","timezone":"America/Sao_Paulo"`, `"2026-12-23T18:05:00-03:00"`},
		{"ISO date", `"2026-12-23T18:05:00Z"`, `"type":"date"`, `"2026-12-23"`},
		{"empty is null", `" "`, `"type":"number"`, `null`},
		{"empty text stays", `""`, `"type":"string"`, `""`},
		{"default", `null`, `"type":"int","default":0`, `0`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runJSON(t, data.ConvertFunctionID, `{"items":[{"v":`+tt.value+`}],"fields":[{"field":"v",`+tt.spec+`}]}`)
			assertJSON(t, `[{"v":`+tt.want+`}]`, out["items"])
		})
	}
}

func TestConvert_Unreadable(t *testing.T) {
	tests := []struct{ name, value, spec string }{
		{"decimal point where a comma is expected", `"1.50"`, `"type":"number","decimal":","`},
		{"decimal comma where a point is expected", `"1,50"`, `"type":"number"`},
		{"text", `"abc"`, `"type":"number"`},
		{"separator alone", `"-"`, `"type":"number"`},
		{"fraction as whole number", `1.5`, `"type":"int"`},
		{"past what a float holds", `1e300`, `"type":"int"`},
		{"impossible date", `"31/02/2026"`, `"type":"date","format":"DD/MM/YYYY"`},
		{"object as number", `{}`, `"type":"number"`},
		{"unknown bool", `"maybe"`, `"type":"bool"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := failJSON(t, data.ConvertFunctionID, `{"items":[{"v":`+tt.value+`}],"fields":[{"field":"v",`+tt.spec+`}]}`)
			assert.Contains(t, got, "item 0: v: cannot read")
		})
	}
}

func TestConvert_Items(t *testing.T) {
	out := runJSON(t, data.ConvertFunctionID,
		`{"items":[{"a":{"n":"1"}},{"a":{"n":"x"}},{"b":1}],"onError":"skip","fields":[{"field":"a.n","type":"int"}]}`)
	assertJSON(t, `[{"a":{"n":1}},{"b":1}]`, out["items"])
	assert.Equal(t, 1, out["errorCount"])

	assert.Contains(t, failJSON(t, data.ConvertFunctionID, `{"items":[],"fields":[{"field":"a","type":"money"}]}`), "type must be")
	assert.Contains(t, failJSON(t, data.ConvertFunctionID, `{"items":[],"fields":[{"field":"a","type":"date","format":"dd/mm"}]}`), "format")
	assert.Contains(t, failJSON(t, data.ConvertFunctionID, `{"items":[],"fields":[{"field":"a","type":"date","timezone":"Mars"}]}`), "timezone")
}

func TestNew_OutputsCanBeStored(t *testing.T) {
	out := runJSON(t, data.TransformFunctionID, `{"data":[1,2],"fields":{"a":"1..3","b":"now()","c":"split(\"a,b\", \",\")"}}`)
	_, err := json.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, failJSON(t, data.TransformFunctionID, `{"data":0,"expression":"1 / data"}`), "finite")
}
