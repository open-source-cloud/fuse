package data

import (
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tableCall(t *testing.T, fn string, input obj) workflow.FunctionOutput {
	t.Helper()
	return call(t, New(nil, nil), fn, input)
}

func TestPivotAndUnpivot(t *testing.T) {
	items := list{
		obj{"city": "Curitiba", "month": "jan", "total": 0.1},
		obj{"city": "Curitiba", "month": "jan", "total": 0.2},
		obj{"city": "Maringá", "month": "feb", "total": 5},
	}

	wide := tableCall(t, PivotFunctionID, obj{"items": items, "groupBy": "city", "column": "month", "field": "total"})

	require.Equal(t, workflow.FunctionSuccess, wide.Status, "%v", wide.Data)
	assert.Equal(t, []string{"jan", "feb"}, wide.Data["columns"])
	assert.Equal(t, list{
		obj{"city": "Curitiba", "jan": 0.3, "feb": nil},
		obj{"city": "Maringá", "jan": nil, "feb": 5},
	}, wide.Data["items"])

	long := tableCall(t, UnpivotFunctionID, obj{"items": wide.Data["items"], "fields": wide.Data["columns"], "nameAs": "month", "valueAs": "total"})

	require.Equal(t, workflow.FunctionSuccess, long.Status, "%v", long.Data)
	assert.Equal(t, list{
		obj{"city": "Curitiba", "month": "jan", "total": 0.3},
		obj{"city": "Maringá", "month": "feb", "total": 5},
	}, long.Data["items"])
}

func TestWindow(t *testing.T) {
	items := make(list, 0, 6)
	for _, v := range []any{10, 12, nil, 6, 0, 3} {
		items = append(items, obj{"v": v})
	}
	tests := map[string]struct {
		spec obj
		want list
	}{
		"row number":     {obj{"op": "rowNumber"}, list{1, 2, 3, 4, 5, 6}},
		"previous":       {obj{"op": "previous", "field": "v", "size": 2}, list{nil, nil, 10, 12, nil, 6}},
		"change":         {obj{"op": "change", "field": "v"}, list{nil, 2, nil, nil, -6, 3}},
		"percent change": {obj{"op": "percentChange", "field": "v"}, list{nil, 20, nil, nil, -100, nil}},
		"cumulative sum": {obj{"op": "cumulativeSum", "field": "v"}, list{10, 22, 22, 28, 28, 31}},
		"moving sum":     {obj{"op": "movingSum", "field": "v", "size": 2.0}, list{nil, 22, 12, 6, 6, 3}},
		"moving average": {obj{"op": "movingAvg", "field": "v", "size": 2}, list{nil, 11, 12, 6, 3, 1.5}},
		"moving min":     {obj{"op": "movingMin", "field": "v", "size": 2}, list{nil, 10, 12, 6, 0, 0}},
		"moving max":     {obj{"op": "movingMax", "field": "v", "size": 2}, list{nil, 12, 12, 6, 6, 3}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.spec["as"] = "out"

			out := tableCall(t, WindowFunctionID, obj{"items": items, "values": list{tt.spec}})

			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			got := list{}
			for _, item := range out.Data["items"].(list) {
				got = append(got, item.(obj)["out"])
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFill(t *testing.T) {
	items := list{obj{"g": 1, "v": nil}, obj{"g": 1, "v": 4}, obj{"g": 2, "v": 9}, obj{"g": 1}, obj{"g": 1, "v": 8}, obj{"g": 2, "v": ""}}
	tests := map[string]struct {
		input  obj
		want   list
		filled int
	}{
		"value":    {obj{"value": 0}, list{0, 4, 9, 0, 8, 0}, 3},
		"previous": {obj{"method": "previous", "groupBy": "g"}, list{nil, 4, 9, 4, 8, 9}, 2},
		"mean":     {obj{"method": "mean", "groupBy": "g"}, list{6, 4, 9, 6, 8, 9}, 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.input["items"], tt.input["fields"] = items, "v"

			out := tableCall(t, FillFunctionID, tt.input)

			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			got := list{}
			for _, item := range out.Data["items"].(list) {
				got = append(got, item.(obj)["v"])
			}
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.filled, out.Data["filled"])
		})
	}
}

func TestTable_Errors(t *testing.T) {
	items := list{obj{"a": 1, "b": "x"}}
	tests := map[string]struct {
		fn    string
		input obj
		want  string
	}{
		"pivot without a column value":  {PivotFunctionID, obj{"groupBy": "a", "column": "c", "op": "count"}, "no value in c"},
		"pivot over a group name":       {PivotFunctionID, obj{"groupBy": "x", "column": "b", "op": "count"}, "which groupBy already has"},
		"pivot of text":                 {PivotFunctionID, obj{"groupBy": "a", "column": "b", "field": "b"}, "use convert first"},
		"unpivot over a field":          {UnpivotFunctionID, obj{"fields": "a", "nameAs": "b"}, "two fields named b"},
		"window without a size":         {WindowFunctionID, obj{"values": list{obj{"op": "movingSum", "field": "a"}}}, "size must be"},
		"window over a field":           {WindowFunctionID, obj{"values": list{obj{"op": "rowNumber", "as": "b"}}}, "already has a field b"},
		"window of text":                {WindowFunctionID, obj{"values": list{obj{"op": "change", "field": "b"}}}, "use convert first"},
		"fill without a value":          {FillFunctionID, obj{"fields": "a"}, "value only with method value"},
		"sample of a negative size":     {SampleFunctionID, obj{"size": -1}, "at least 0"},
		"slice with a part of a number": {SliceFunctionID, obj{"offset": 1.5}, "whole number"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.input["items"] = items

			out := tableCall(t, tt.fn, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}
