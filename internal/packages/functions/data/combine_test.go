package data_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/stretchr/testify/assert"
)

const joinLists = `"left":[{"id":1,"name":"Ana"},{"id":2,"name":"Bia"},{"id":null,"name":"Cid"}],` +
	`"right":[{"customer":1,"name":"order A"},{"customer":1,"name":"order B"},{"customer":9,"name":"order C"},{"customer":null,"name":"order D"}],` +
	`"on":[{"left":"id","right":"customer"}]`

func TestJoin(t *testing.T) {
	matches := `{"id":1,"name":"Ana","customer":1,"right_name":"order A"},{"id":1,"name":"Ana","customer":1,"right_name":"order B"}`
	leftOnly := `{"id":2,"name":"Bia"},{"id":null,"name":"Cid"}`
	rightOnly := `{"customer":9,"right_name":"order C"},{"customer":null,"right_name":"order D"}`
	tests := map[string]string{
		"":      `[` + matches + `]`,
		"left":  `[` + matches + `,` + leftOnly + `]`,
		"right": `[` + matches + `,` + rightOnly + `]`,
		"full":  `[` + matches + `,` + leftOnly + `,` + rightOnly + `]`,
		"anti":  `[` + leftOnly + `]`,
	}
	for kind, want := range tests {
		t.Run(kind, func(t *testing.T) {
			out := runJSON(t, data.JoinFunctionID, `{`+joinLists+`,"type":"`+kind+`"}`)
			assertJSON(t, want, out["items"])
			assertJSON(t, `[1,2,2]`, []any{out["matched"], out["leftOnly"], out["rightOnly"]})
		})
	}
}

func TestJoin_SameFieldName(t *testing.T) {
	out := runJSON(t, data.JoinFunctionID, `{"left":[{"id":1,"a":1}],"right":[{"id":1,"b":2},{"id":3,"b":4}],"on":"id","type":"full"}`)
	assertJSON(t, `[{"id":1,"a":1,"b":2},{"id":3,"b":4}]`, out["items"])
}

func TestJoin_TextAndNumberDoNotMatch(t *testing.T) {
	out := runJSON(t, data.JoinFunctionID, `{"left":[{"id":"1"}],"right":[{"id":1}],"on":["id"]}`)
	assert.Equal(t, 0, out["count"])
}

func TestJoin_Errors(t *testing.T) {
	assert.Contains(t, failJSON(t, data.JoinFunctionID, `{"left":[],"right":[]}`), "on is required")
	assert.Contains(t, failJSON(t, data.JoinFunctionID, `{"left":[],"right":[],"on":[{"left":"a"}]}`), "on[0]")
	assert.Contains(t, failJSON(t, data.JoinFunctionID, `{"left":[1],"right":[],"on":["a"]}`), "left[0] must be an object")
	assert.Contains(t, failJSON(t, data.JoinFunctionID,
		`{"left":[{"id":1,"n":1,"right_n":1}],"right":[{"id":1,"n":2}],"on":["id"]}`), "another rightPrefix")
}

func TestCompare(t *testing.T) {
	input := `"before":[{"id":1,"p":10,"at":"a"},{"id":2,"p":5},{"id":3}],"after":[{"id":1,"p":12,"at":"b"},{"id":3,"p":null},{"id":4}],"by":["id"]`

	out := runJSON(t, data.CompareFunctionID, `{`+input+`}`)
	assertJSON(t, `[{"id":4}]`, out["added"])
	assertJSON(t, `[{"id":2,"p":5}]`, out["removed"])
	assertJSON(t, `[{"before":{"id":1,"p":10,"at":"a"},"after":{"id":1,"p":12,"at":"b"},"fields":["at","p"]}]`, out["changed"])
	assert.Equal(t, 1, out["sameCount"])

	out = runJSON(t, data.CompareFunctionID, `{`+input+`,"fields":["id"]}`)
	assert.Equal(t, 0, out["changedCount"])

	assert.Contains(t, failJSON(t, data.CompareFunctionID, `{"before":[{"id":1},{"id":1}],"after":[],"by":["id"]}`), "use unique first")
	assert.Contains(t, failJSON(t, data.CompareFunctionID, `{"before":[{}],"after":[],"by":["id"]}`), "has no value")
}

func TestConcat(t *testing.T) {
	assertJSON(t, `[1,2,3]`, runJSON(t, data.ConcatFunctionID, `{"first":[1],"second":[2,3]}`)["items"])
	assertJSON(t, `[1,2]`, runJSON(t, data.ConcatFunctionID, `{"lists":[[1],null,[2]]}`)["items"])
	assert.Contains(t, failJSON(t, data.ConcatFunctionID, `{}`), "set first and second, or lists")
	assert.Contains(t, failJSON(t, data.ConcatFunctionID, `{"lists":[1]}`), "entry 0 must be a list")
}

func TestMerge(t *testing.T) {
	pair := `"first":{"a":{"x":1,"y":2},"l":[1],"n":1},"second":{"a":{"y":3},"l":[2],"n":null}`
	assertJSON(t, `{"a":{"x":1,"y":3},"l":[2],"n":null}`, runJSON(t, data.MergeFunctionID, `{`+pair+`}`)["result"])
	assertJSON(t, `{"a":{"y":3},"l":[2],"n":1}`, runJSON(t, data.MergeFunctionID, `{`+pair+`,"mode":"shallow","skipNull":true}`)["result"])
	assertJSON(t, `{"a":3}`, runJSON(t, data.MergeFunctionID, `{"objects":[{"a":1},{"a":2},{"a":3}]}`)["result"])
	assert.Contains(t, failJSON(t, data.MergeFunctionID, `{"first":{},"objects":[]}`), "not both")
}

func TestMerge_DoesNotChangeItsInput(t *testing.T) {
	first := obj{"a": obj{"x": 1}}
	runInput(t, data.MergeFunctionID, obj{"first": first, "second": obj{"a": obj{"x": 2}}})
	assert.Equal(t, obj{"a": obj{"x": 1}}, first)
}
