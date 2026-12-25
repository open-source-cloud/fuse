package data

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// houses is described in the expected values below by pandas 2, SciPy and statsmodels.
func houses() list {
	areas, rooms := []int{50, 62, 75, 80, 95, 110, 120, 60}, []int{1, 2, 2, 3, 3, 4, 3, 1}
	prices := []int{210, 260, 290, 340, 365, 455, 440, 230}
	out := make(list, 0, len(areas))
	for i := range areas {
		out = append(out, obj{"area": areas[i], "rooms": rooms[i], "price": prices[i], "side": string(rune('a' + i%2))})
	}
	return out
}

func statsCall(t *testing.T, fn string, input obj) obj {
	t.Helper()
	out := call(t, NewStats(nil), fn, input)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

func assertNear(t *testing.T, want map[string]float64, got obj) {
	t.Helper()
	for name, w := range want {
		g, ok := got[name].(float64)
		require.True(t, ok, "%s is %v", name, got[name])
		assert.InEpsilon(t, w, g, 1e-9, name)
	}
}

func TestDescribe(t *testing.T) {
	items := append(houses(), obj{"side": "a", "price": ""})

	out := statsCall(t, DescribeFunctionID, obj{"items": items})

	assert.Equal(t, 9, out["count"])
	fields := out["fields"].([]any)
	require.Len(t, fields, 3, "side holds text")
	price := fields[1].(obj)
	assert.Equal(t, "price", price["field"])
	assert.Equal(t, 8, price["count"])
	assert.Equal(t, 1, price["missing"])
	assertNear(t, map[string]float64{
		"sum": 2590, "mean": 323.75, "std": 92.3019114490207, "min": 210, "p25": 252.5, "median": 315, "p75": 383.75, "p95": 449.75, "max": 455,
	}, price)
}

func TestDescribe_FiguresThatDoNotExistAreNull(t *testing.T) {
	out := statsCall(t, DescribeFunctionID, obj{"items": list{obj{"a": 1}}, "fields": list{"a", "b"}})

	one, none := out["fields"].([]any)[0].(obj), out["fields"].([]any)[1].(obj)
	assert.Nil(t, one["std"])
	assert.InDelta(t, 1, one["median"], 0)
	assert.Nil(t, none["mean"])
	assert.Equal(t, 1, none["missing"])
}

func TestHistogram(t *testing.T) {
	items := make(list, 0, 7)
	for _, n := range []any{0, 1, 2.5, 5, 9.9, 10, nil} {
		items = append(items, obj{"n": n})
	}

	out := statsCall(t, HistogramFunctionID, obj{"items": items, "field": "n", "bins": 4})

	assert.Equal(t, []any{
		obj{"from": 0.0, "to": 2.5, "count": 2}, obj{"from": 2.5, "to": 5.0, "count": 1},
		obj{"from": 5.0, "to": 7.5, "count": 1}, obj{"from": 7.5, "to": 10.0, "count": 2},
	}, out["bins"])
	assert.Equal(t, 1, out["missing"])
}

func TestCorrelation(t *testing.T) {
	tests := map[string][]float64{
		"pearson":  {0.9809078714370342, 0.9393603958240095, 0.8665743298372546},
		"spearman": {0.9761904761904762, 0.9636241116594316, 0.9142074905486915},
	}
	for method, want := range tests {
		t.Run(method, func(t *testing.T) {
			items := append(houses(), obj{"area": 1, "rooms": nil, "price": 1})

			out := statsCall(t, CorrelationFunctionID, obj{"items": items, "fields": list{"area", "rooms", "price"}, "method": method})

			pairs := out["pairs"].([]any)
			require.Len(t, pairs, 3)
			for i, pair := range pairs {
				assertNear(t, map[string]float64{"value": want[i]}, pair.(obj))
			}
			assert.Equal(t, "price", pairs[0].(obj)["b"], "strongest first")
			assert.Equal(t, 8, out["count"])
			assert.Equal(t, 1, out["skipped"])
		})
	}
	t.Run("a field that never changes", func(t *testing.T) {
		out := statsCall(t, CorrelationFunctionID, obj{"items": list{obj{"a": 1, "b": 1}, obj{"a": 2, "b": 1}}, "fields": list{"a", "b"}})
		assert.Nil(t, out["pairs"].([]any)[0].(obj)["value"])
	})
}

func TestRegressionAndPredict(t *testing.T) {
	out := statsCall(t, RegressionFunctionID, obj{"items": houses(), "target": "price", "features": list{"area", "rooms"}})

	assertNear(t, map[string]float64{"r2": 0.9942221260736739, "adjustedR2": 0.9919109765031434, "residualStd": 8.301541498797386}, out)
	assertNear(t, map[string]float64{"coefficient": 2.4793696778158214, "stdError": 0.2520417386648596, "tValue": 9.837139241102618, "pValue": 0.00018494312241404295}, out["features"].([]any)[0].(obj))
	assertNear(t, map[string]float64{"coefficient": 31.214116407690256, "stdError": 5.927766951861661, "tValue": 5.265746217956025, "pValue": 0.00328327108506691}, out["features"].([]any)[1].(obj))
	assertNear(t, map[string]float64{"intercept": 47.54784478974608}, out["model"].(obj))

	predicted := statsCall(t, PredictFunctionID, obj{"items": list{obj{"area": 100, "rooms": 2}, obj{"area": 100}}, "model": out["model"]})

	items := predicted["items"].([]any)
	assertNear(t, map[string]float64{"predicted_price": 47.54784478974608 + 247.93696778158214 + 62.42823281538051}, items[0].(obj))
	assert.Nil(t, items[1].(obj)["predicted_price"])
}

func TestTTest(t *testing.T) {
	out := statsCall(t, TTestFunctionID, obj{"items": houses(), "field": "price", "groupBy": "side"})

	assertNear(t, map[string]float64{"tValue": -0.07095500661777421, "pValue": 0.9457401925854507, "freedom": 5.998137549713843, "difference": -5}, out)
}

func TestOutliers(t *testing.T) {
	items := append(houses(), obj{"price": 5000})

	out := statsCall(t, OutliersFunctionID, obj{"items": items, "field": "price"})

	assert.Equal(t, []any{obj{"price": 5000}}, out["items"])
	assertNear(t, map[string]float64{"low": 260 - 1.5*180, "high": 440 + 1.5*180}, out)
}

func TestMatrix(t *testing.T) {
	a := list{list{2, 1}, list{1, 3}}
	tests := map[string]struct {
		input obj
		want  any
	}{
		"multiply":    {obj{"op": "multiply", "a": a, "b": list{list{1}, list{2}}}, `[[4],[7]]`},
		"transpose":   {obj{"op": "transpose", "a": list{list{1, 2, 3}}}, `[[1],[2],[3]]`},
		"determinant": {obj{"op": "determinant", "a": a}, `5`},
		"inverse":     {obj{"op": "inverse", "a": list{list{2, 0}, list{0, 4}}}, `[[0.5,0],[0,0.25]]`},
		"solve":       {obj{"op": "solve", "a": list{list{2, 0}, list{0, 4}}, "b": list{list{6}, list{8}}}, `[[3],[2]]`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			result := statsCall(t, MatrixFunctionID, tt.input)["result"]
			if n, ok := result.(float64); ok {
				result = math.Round(n*1e9) / 1e9
			}
			assert.JSONEq(t, tt.want.(string), asJSON(t, result))
		})
	}
}

func TestOptimize(t *testing.T) {
	// The known example: 3x + 5y with x <= 4, 2y <= 12 and 3x + 2y <= 18 is 36 at (2, 6).
	out := statsCall(t, OptimizeFunctionID, obj{
		"objective": obj{"x": 3, "y": 5, "unused": -1},
		"constraints": list{
			obj{"name": "hours", "terms": obj{"y": 2}, "op": "<=", "value": 12},
			obj{"terms": obj{"x": 3, "y": 2}, "op": "<=", "value": 18},
		},
		"bounds": obj{"x": obj{"max": 4}, "unused": obj{"min": 1}},
	})

	assert.InDelta(t, 35, out["total"], 1e-9)
	values := out["values"].(obj)
	assert.InDelta(t, 2, values["x"], 1e-9)
	assert.InDelta(t, 6, values["y"], 1e-9)
	assert.InDelta(t, 1, values["unused"], 1e-9)
	assert.Equal(t, "hours", out["constraints"].([]any)[0].(obj)["name"])
	assert.Len(t, out["constraints"], 2, "a max is not reported as a constraint")
}

// The solver cannot be stopped, so the largest plan allowed has to end by itself.
func TestOptimize_LargestPlan(t *testing.T) {
	objective, constraints := obj{}, make(list, 0, maxConstraints)
	random := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- test data
	name := func(i int) string { return "v" + string(rune('A'+i/26)) + string(rune('a'+i%26)) }
	for i := range maxVariables {
		objective[name(i)] = 1 + random.IntN(20)
	}
	for i := range maxConstraints {
		terms := obj{}
		for j := range maxVariables {
			terms[name(j)] = 1 + random.IntN(50)
		}
		constraints = append(constraints, obj{"terms": terms, "op": "<=", "value": 1000 + i})
	}
	start := time.Now()

	out := statsCall(t, OptimizeFunctionID, obj{"objective": objective, "constraints": constraints})

	assert.Positive(t, out["total"])
	assert.Less(t, time.Since(start), 20*time.Second)
}

func TestStats_Errors(t *testing.T) {
	limited := func(op string, value int) list {
		return list{obj{"terms": obj{"x": 1}, "op": op, "value": value}}
	}
	tests := map[string]struct {
		fn    string
		input obj
		want  string
	}{
		"text":                    {DescribeFunctionID, obj{"items": houses(), "fields": "side"}, "use convert first"},
		"same feature twice":      {RegressionFunctionID, obj{"items": houses(), "target": "price", "features": list{"area", "area"}}, "twice"},
		"too few items":           {RegressionFunctionID, obj{"items": houses()[:2], "target": "price", "features": list{"area", "rooms"}}, "at least 3 items"},
		"feature without changes": {RegressionFunctionID, obj{"items": list{obj{"a": 1, "b": 1}, obj{"a": 1, "b": 2}, obj{"a": 1, "b": 3}}, "target": "b", "features": "a"}, "same value"},
		"feature from another":    {RegressionFunctionID, obj{"items": list{obj{"a": 1, "c": 2, "b": 1}, obj{"a": 2, "c": 4, "b": 2}, obj{"a": 3, "c": 6, "b": 5}, obj{"a": 4, "c": 8, "b": 5}}, "target": "b", "features": list{"a", "c"}}, "remove one"},
		"not a model":             {PredictFunctionID, obj{"items": houses(), "model": obj{"a": 1}}, "output of regression"},
		"three groups":            {TTestFunctionID, obj{"items": houses(), "field": "price", "groupBy": "area"}, "more than two values"},
		"rows of other lengths":   {MatrixFunctionID, obj{"op": "transpose", "a": list{list{1}, list{1, 2}}}, "same length"},
		"no inverse":              {MatrixFunctionID, obj{"op": "inverse", "a": list{list{1, 2}, list{2, 4}}}, "no exact answer"},
		"sizes that do not fit":   {MatrixFunctionID, obj{"op": "multiply", "a": list{list{1, 2}}, "b": list{list{1}}}, "must have 2 rows"},
		"nothing limits the plan": {OptimizeFunctionID, obj{"objective": obj{"x": 1}, "constraints": limited(">=", 1)}, "nothing limits"},
		"impossible plan":         {OptimizeFunctionID, obj{"objective": obj{"x": 1}, "constraints": append(limited(">=", 5), limited("<=", 1)...)}, "no values satisfy"},
		"unknown variable":        {OptimizeFunctionID, obj{"objective": obj{"x": 1}, "constraints": limited("<=", 1), "bounds": obj{"y": obj{"max": 1}}}, "not a variable"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := call(t, NewStats(nil), tt.fn, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}
