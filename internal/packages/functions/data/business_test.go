package data

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestABCCurve(t *testing.T) {
	items := list{
		obj{"product": "vase", "total": 500}, obj{"product": "lamp", "total": 100}, obj{"product": "vase", "total": 290},
		obj{"product": "hook", "total": 60}, obj{"product": "clip", "total": 50}, obj{"product": "gift", "total": -10},
	}

	out := analysisCall(t, ABCFunctionID, obj{"items": items, "groupBy": "product", "field": "total"})

	classes := make([]string, 0, 5)
	for _, row := range out["items"].([]any) {
		row := row.(obj)
		classes = append(classes, fmt.Sprintf("%v %v %v %v", row["rank"], row["product"], row["class"], row["cumulativePercent"]))
	}
	// vase is 79% alone, so lamp, which crosses 80%, is still an A.
	assert.Equal(t, []string{"1 vase A 79", "2 lamp A 89", "3 hook B 95", "4 clip C 100", "5 gift C 100"}, classes)
	assert.InDelta(t, 1000, out["total"], 0)
	assert.Equal(t, obj{"class": "A", "count": 2, "countPercent": 40.0, "total": 890.0, "sharePercent": 89.0}, out["classes"].([]any)[0])
}

func visits(customer string, amount int, days ...string) list {
	out := make(list, 0, len(days))
	for _, d := range days {
		out = append(out, obj{"customer": customer, "amount": amount, "date": d})
	}
	return out
}

func TestSegments(t *testing.T) {
	items := visits("loyal", 900, "2026-09-01", "2026-10-01", "2026-11-01", "2026-12-01")
	items = append(items, visits("fading", 300, "2026-06-01", "2026-07-01", "2026-08-01", "2026-09-10")...)
	items = append(items, visits("gone", 50, "2026-01-01", "2026-02-01", "2026-03-01")...)
	items = append(items, visits("yearly", 100, "2023-12-01", "2024-12-01", "2025-12-01", "2026-10-01")...)
	items = append(items, visits("first", 20, "2026-12-10")...)
	items = append(items, visits("refund", -20, "2026-12-10")...)

	out := analysisCall(t, SegmentsFunctionID, obj{"items": items, "customer": "customer", "date": "date", "amount": "amount", "until": "2026-12-20"})

	found := map[string]string{}
	for _, row := range out["items"].([]any) {
		row := row.(obj)
		found[row["customer"].(string)] = fmt.Sprint(row["activity"], row["value"])
	}
	assert.Equal(t, map[string]string{
		"loyal": "activeA", "fading": "slowingA", "gone": "lostC", "yearly": "activeB", "first": "newC",
	}, found, "a customer who buys once a year is not late after three months")
	assert.Equal(t, 1, out["left"])
	assert.Len(t, out["segments"], 5)
	assert.Equal(t, "2026-12-20", out["until"])
}

func TestSegments_NobodyBoughtTwice(t *testing.T) {
	out := analysisCall(t, SegmentsFunctionID, obj{"items": visits("one", 10, "2026-12-10"), "customer": "customer", "date": "date", "amount": "amount"})

	assert.Nil(t, out["typicalDays"])
	assert.Equal(t, "unknown", out["items"].([]any)[0].(obj)["activity"])
}

func TestScenarios(t *testing.T) {
	input := obj{
		"items":  list{obj{"units": 10, "price": 100}, obj{"units": 5, "price": 40}},
		"values": obj{"tax": 0.1, "volume": 1, "fixed": 100},
		"scenarios": list{
			obj{"name": "new tax", "values": obj{"tax": 0.2}},
			obj{"name": "sales fall", "changePercent": obj{"volume": -50}},
			obj{"name": "nothing sold", "values": obj{"volume": 0}},
		},
		"formulas": list{
			obj{"as": "revenue", "expression": "item.units * item.price * values.volume"},
			obj{"as": "tax", "expression": "result.revenue * values.tax"},
		},
		"ratios": obj{"profit": "result.revenue - result.tax - values.fixed", "margin": "(result.revenue - result.tax - values.fixed) / result.revenue"},
	}

	out := analysisCall(t, ScenariosFunctionID, input)

	rows := out["items"].([]any)
	require.Len(t, rows, 4)
	assert.Equal(t, obj{"revenue": 1200.0, "tax": 120.0, "profit": 980.0, "margin": 0.816667}, rows[0].(obj)["results"])
	assert.Equal(t, obj{"revenue": 0.0, "tax": 120.0, "profit": -120.0, "margin": -0.1}, rows[1].(obj)["difference"])
	assert.Equal(t, obj{"revenue": -50.0, "tax": -50.0, "profit": -55.102041, "margin": -10.204082}, rows[2].(obj)["differencePercent"])
	assert.Nil(t, rows[3].(obj)["results"].(obj)["margin"], "there is no margin without revenue")

	delete(input, "items")
	input["formulas"] = list{obj{"as": "cost", "expression": "values.fixed * (1 + values.tax)"}}
	delete(input, "ratios")
	alone := analysisCall(t, ScenariosFunctionID, input)
	assert.InDelta(t, 120, alone["items"].([]any)[1].(obj)["results"].(obj)["cost"], 1e-9)
}

func TestChoose(t *testing.T) {
	items := list{
		obj{"id": "a", "profit": 60, "cost": 10, "hours": 1}, obj{"id": "b", "profit": 100, "cost": 20, "hours": 1},
		obj{"id": "c", "profit": 120, "cost": 30, "hours": 1}, obj{"id": "d", "profit": -5, "cost": 0, "hours": 0},
	}

	out := analysisCall(t, ChooseFunctionID, obj{"items": items, "value": "profit", "limits": obj{"cost": 50, "hours": 2}})

	assert.Equal(t, []any{items[1], items[2]}, out["items"])
	assert.Equal(t, 2, len(out["rejected"].([]any)))
	assert.InDelta(t, 220, out["total"], 0)
	assert.Equal(t, obj{"cost": 50.0, "hours": 2.0}, out["used"])
	assert.Equal(t, true, out["exact"])
}

func TestChoose_IsTheBestOfAllChoices(t *testing.T) {
	random := rand.New(rand.NewPCG(11, 12)) // #nosec G404 -- test data
	for range 100 {
		items := make(list, 12)
		for i := range items {
			items[i] = obj{"v": 1 + random.IntN(50), "a": random.IntN(20), "b": random.IntN(20)}
		}
		best := 0
		for set := range 1 << len(items) {
			v, a, b := 0, 0, 0
			for i, item := range items {
				if set>>i&1 == 1 {
					v, a, b = v+item.(obj)["v"].(int), a+item.(obj)["a"].(int), b+item.(obj)["b"].(int)
				}
			}
			if a <= 50 && b <= 40 {
				best = max(best, v)
			}
		}

		out := analysisCall(t, ChooseFunctionID, obj{"items": items, "value": "v", "limits": obj{"a": 50, "b": 40}})

		require.InDelta(t, best, out["total"], 1e-6)
		require.Equal(t, true, out["exact"])
	}
}

func TestChoose_LargeChoiceEnds(t *testing.T) {
	random := rand.New(rand.NewPCG(13, 14)) // #nosec G404 -- test data
	items := make(list, maxOptions)
	for i := range items {
		weight := 100 + random.IntN(900)
		items[i] = obj{"v": weight + 100, "a": weight, "b": 100 + random.IntN(900)}
	}
	start := time.Now()

	out := analysisCall(t, ChooseFunctionID, obj{"items": items, "value": "v", "limits": obj{"a": 200000, "b": 200000}})

	t.Log(time.Since(start), out["exact"], out["total"], out["bestPossible"])
	assert.Less(t, time.Since(start), 20*time.Second)
	assert.InEpsilon(t, out["bestPossible"], out["total"], 0.01)
}

const morning = "2026-12-28T08:00:00-03:00"

func TestSchedule(t *testing.T) {
	items := list{
		obj{"id": "long", "hours": 8, "color": "red"},
		obj{"id": "urgent", "hours": 2, "color": "blue", "due": "2026-12-28T10:00:00"},
		obj{"id": "red", "hours": 1, "color": "red", "due": "2026-12-28"},
		obj{"id": "big", "hours": 3, "color": "red", "on": "B"},
	}

	out := analysisCall(t, ScheduleFunctionID, obj{
		"items": items, "start": morning, "machines": list{"A", obj{"name": "B", "from": "2026-12-28T09:00:00"}},
		"duration": "hours", "due": "due", "allowed": "on", "setupBy": "color", "setup": 0.5,
	})

	plans := map[string]obj{}
	for _, item := range out["items"].([]any) {
		plans[item.(obj)["id"].(string)] = item.(obj)["plan"].(obj)
	}
	assert.Equal(t, "A", plans["urgent"]["machine"], "only A is free in time")
	assert.Equal(t, "2026-12-28T10:00:00-03:00", plans["urgent"]["end"])
	assert.Equal(t, "B", plans["big"]["machine"])
	assert.Equal(t, 0, out["lateJobs"])
	assert.Nil(t, plans["long"]["lateHours"])
	assert.Equal(t, 1, out["inOrder"].(obj)["lateJobs"])
	assert.Equal(t, "2026-12-28T18:30:00-03:00", out["end"], "2 h, half an hour of change and 8 h")
}

// permute calls each with every order of items.
func permute(items []int, at int, each func([]int)) {
	if at == len(items) {
		each(items)
		return
	}
	for i := at; i < len(items); i++ {
		items[at], items[i] = items[i], items[at]
		permute(items, at+1, each)
		items[at], items[i] = items[i], items[at]
	}
}

func TestSchedule_IsCloseToTheBestPlan(t *testing.T) {
	random := rand.New(rand.NewPCG(15, 16)) // #nosec G404 -- test data
	start, err := time.Parse(time.RFC3339, morning)
	require.NoError(t, err)
	found, best, given, same := 0.0, 0.0, 0.0, 0
	const rounds = 60
	for range rounds {
		items, hours, due := make(list, 6), make([]int, 6), make([]int, 6)
		for i := range items {
			hours[i], due[i] = 1+random.IntN(9), 3+random.IntN(12)
			items[i] = obj{"hours": hours[i], "due": start.Add(time.Duration(due[i]) * time.Hour).Format(time.RFC3339)}
		}
		// A 0 to 6 in the order says where the second machine begins.
		least := math.Inf(1)
		permute([]int{0, 1, 2, 3, 4, 5}, 0, func(order []int) {
			for split := range len(order) + 1 {
				late, at := 0, 0
				for n, j := range order {
					if n == split {
						at = 0
					}
					at += hours[j]
					late += max(0, at-due[j])
				}
				least = min(least, float64(late))
			}
		})

		out := analysisCall(t, ScheduleFunctionID, obj{"items": items, "start": morning, "machines": list{"A", "B"}, "duration": "hours", "due": "due"})

		late := out["lateHours"].(float64)
		require.GreaterOrEqual(t, late, least-1e-6)
		if late < least+1e-6 {
			same++
		}
		found, best, given = found+late, best+least, given+out["inOrder"].(obj)["lateHours"].(float64)
	}
	t.Logf("late hours: %.0f found, %.0f best, %.0f in the order given; %d of %d plans are the best one", found, best, given, same, rounds)
	assert.Less(t, found, 1.05*best)
}

func TestSchedule_LargeQueueEnds(t *testing.T) {
	random := rand.New(rand.NewPCG(17, 18)) // #nosec G404 -- test data
	items := make(list, maxJobs)
	for i := range items {
		items[i] = obj{"minutes": 20 + random.IntN(400), "color": random.IntN(6), "due": time.Date(2026, 12, 29+random.IntN(12), 0, 0, 0, 0, time.UTC).Format(time.DateOnly)}
	}
	start := time.Now()

	out := analysisCall(t, ScheduleFunctionID, obj{
		"items": items, "start": morning, "machines": list{"1", "2", "3", "4", "5", "6"}, "unit": "minutes", "duration": "minutes", "due": "due", "setupBy": "color", "setup": 15,
	})

	t.Log(time.Since(start), out["lateHours"], out["inOrder"])
	assert.Equal(t, maxJobs, out["count"])
	assert.Less(t, time.Since(start), 20*time.Second)
}

func comparison(t *testing.T, out obj) obj {
	t.Helper()
	require.Len(t, out["items"], 1)
	return out["items"].([]any)[0].(obj)
}

func pages(visitors, a, b int) list {
	return list{obj{"page": "old", "people": visitors, "bought": a}, obj{"page": "new", "people": visitors, "bought": b}}
}

func TestABTest_Conversions(t *testing.T) {
	tests := map[string]struct {
		items list
		want  string
	}{
		"better":            {pages(4000, 200, 260), "better"},
		"worse":             {pages(4000, 260, 200), "worse"},
		"could be luck":     {pages(400, 20, 26), "notEnough"},
		"too few events":    {pages(100, 0, 4), "notEnough"},
		"the same, for all": {pages(100000, 30000, 30100), "noRelevantDifference"},
		"nobody came":       {pages(0, 0, 0), "notEnough"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := analysisCall(t, ABTestFunctionID, obj{"items": tt.items, "variant": "page", "visitors": "people", "conversions": "bought"})

			assert.Equal(t, tt.want, comparison(t, out)["verdict"])
			if tt.want == "better" {
				assert.Equal(t, "new", out["winner"])
			} else {
				assert.Nil(t, out["winner"])
			}
		})
	}
	// The expected values are from statsmodels.
	row := comparison(t, analysisCall(t, ABTestFunctionID, obj{"items": tests["better"].items, "variant": "page", "visitors": "people", "conversions": "bought"}))
	assertNear(t, map[string]float64{"pValue": 0.003956786600976492, "low": 0.0047988895753926526, "high": 0.025254129469704567, "changePercent": 30}, row)
}

func TestABTest_NumbersAndAnswers(t *testing.T) {
	items := list{}
	for i := range 90 {
		if i < 40 {
			items = append(items, obj{"v": "a", "spent": 10 + i%7})
		} else {
			items = append(items, obj{"v": "b", "spent": 11.5 + float64((i-40)%9)})
		}
	}
	// The expected values are from SciPy.
	out := analysisCall(t, ABTestFunctionID, obj{"items": items, "variant": "v", "result": "spent"})
	row := comparison(t, out)
	assert.Equal(t, "better", row["verdict"])
	assertNear(t, map[string]float64{"pValue": 2.6188948268134274e-06, "low": 1.4660537358027368, "high": 3.383946264197265, "difference": 2.425}, row)

	answers := make(list, 0, 2000)
	for i := range 2000 {
		answers = append(answers, obj{"v": i%2 == 0, "yes": i%20 == 0 || i%5 == 1})
	}
	out = analysisCall(t, ABTestFunctionID, obj{"items": answers, "variant": "v", "result": "yes", "control": false})
	assert.Equal(t, 300, out["variants"].([]any)[0].(obj)["conversions"])
	assert.Equal(t, "better", comparison(t, out)["verdict"], "300 of 1000 against 200 of 1000")
}

func TestABTest_UnevenSplit(t *testing.T) {
	input := obj{"items": list{obj{"p": "a", "n": 5000, "y": 500}, obj{"p": "b", "n": 4000, "y": 400}}, "variant": "p", "visitors": "n", "conversions": "y"}
	assert.Len(t, analysisCall(t, ABTestFunctionID, input)["warnings"], 1)
	input["evenSplit"] = false
	assert.Empty(t, analysisCall(t, ABTestFunctionID, input)["warnings"])
}

// Without any difference, few tests may name a winner, also with several variants.
func TestABTest_SeldomFindsWhatIsNotThere(t *testing.T) {
	random := rand.New(rand.NewPCG(19, 20)) // #nosec G404 -- test data
	wrong := 0
	const rounds = 1000
	for range rounds {
		items := make(list, 0, 4)
		for _, name := range []string{"a", "b", "c", "d"} {
			yes := 0
			for range 1000 {
				if random.Float64() < 0.1 {
					yes++
				}
			}
			items = append(items, obj{"p": name, "n": 1000, "y": yes})
		}
		out := analysisCall(t, ABTestFunctionID, obj{"items": items, "variant": "p", "visitors": "n", "conversions": "y"})
		for _, row := range out["items"].([]any) {
			if v := row.(obj)["verdict"]; v == "better" || v == "worse" {
				wrong++
				break
			}
		}
	}
	t.Logf("%d of %d", wrong, rounds)
	assert.Less(t, wrong, 65)
}

func TestBusiness_FilesGiveTheSameAsValues(t *testing.T) {
	store := newFiles()
	items := make(list, 0, 40)
	for i := range 40 {
		items = append(items, obj{"who": fmt.Sprint("c", i%7), "date": fmt.Sprintf("2026-%02d-10", i%12+1), "total": 10 + i*3%17, "v": i % 2, "yes": i%3 == 0})
	}
	ref := writeRows(t, store, "in.gz", items)
	tests := map[string]obj{
		ABCFunctionID:       {"groupBy": "who", "field": "total"},
		SegmentsFunctionID:  {"customer": "who", "date": "date", "amount": "total"},
		ScenariosFunctionID: {"values": obj{"x": 1}, "scenarios": list{obj{"name": "two", "values": obj{"x": 2}}}, "formulas": list{obj{"as": "y", "expression": "item.total * values.x"}}},
		ScheduleFunctionID:  {"start": morning, "machines": list{"A", "B"}, "duration": "total"},
		ChooseFunctionID:    {"value": "total", "limits": obj{"total": 100}},
		ABTestFunctionID:    {"variant": "v", "result": "yes"},
	}
	for fn, input := range tests {
		t.Run(fn, func(t *testing.T) {
			input["items"] = items
			want := call(t, NewAnalysis(store), fn, input)
			require.Equal(t, workflow.FunctionSuccess, want.Status, "%v", want.Data)
			delete(input, "items")
			input["rowsFile"] = ref
			got := call(t, NewAnalysis(store), fn, input)
			require.Equal(t, workflow.FunctionSuccess, got.Status, "%v", got.Data)
			assert.JSONEq(t, asJSON(t, want.Data), asJSON(t, got.Data))
		})
	}
}

func TestBusiness_Errors(t *testing.T) {
	one := list{obj{"id": 1, "total": 1, "date": "2026-12-01", "on": "Z"}}
	formula := list{obj{"as": "y", "expression": "values.x"}}
	tests := map[string]struct {
		fn    string
		input obj
		want  string
	}{
		"class limits":     {ABCFunctionID, obj{"items": one, "groupBy": "id", "field": "total", "a": 95, "b": 80}, "a must be above 0 and below b"},
		"hidden field":     {ABCFunctionID, obj{"items": one, "groupBy": "total", "field": "total"}, "cannot write a field total"},
		"no purchases":     {SegmentsFunctionID, obj{"items": list{}, "customer": "id", "date": "date", "amount": "total"}, "no item has"},
		"typing error":     {ScenariosFunctionID, obj{"values": obj{"x": 1}, "scenarios": list{obj{"name": "a", "values": obj{"z": 2}}}, "formulas": formula}, "z is not in values"},
		"nothing changes":  {ScenariosFunctionID, obj{"values": obj{"x": 1}, "scenarios": list{obj{"name": "a"}}, "formulas": formula}, "nothing changes"},
		"text as a result": {ScenariosFunctionID, obj{"values": obj{"x": 1}, "scenarios": list{obj{"name": "a", "values": obj{"x": 2}}}, "formulas": list{obj{"as": "y", "expression": "\"a\""}}}, "must give a number"},
		"cost below 0":     {ChooseFunctionID, obj{"items": list{obj{"v": 1, "c": -1}}, "value": "v", "limits": obj{"c": 1}}, "cannot be below 0"},
		"no such machine":  {ScheduleFunctionID, obj{"items": one, "start": morning, "machines": list{"A"}, "duration": "total", "allowed": "on"}, "Z is not one of the machines"},
		"no start":         {ScheduleFunctionID, obj{"items": one, "machines": list{"A"}, "duration": "total"}, "start must be a time"},
		"one variant":      {ABTestFunctionID, obj{"items": one, "variant": "id", "result": "total"}, "at least two variants"},
		"both ways":        {ABTestFunctionID, obj{"items": one, "variant": "id", "result": "total", "visitors": "total", "conversions": "total"}, "either result"},
		"unknown control":  {ABTestFunctionID, obj{"items": pages(10, 1, 1), "variant": "page", "visitors": "people", "conversions": "bought", "control": "x"}, "no item has the variant x"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := call(t, NewAnalysis(nil), tt.fn, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}
