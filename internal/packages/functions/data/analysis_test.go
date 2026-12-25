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

func analysisCall(t *testing.T, fn string, input obj) obj {
	t.Helper()
	out := call(t, NewAnalysis(nil), fn, input)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	return out.Data
}

// verdicts writes each row of reconcile as status:left-right, with the id of the records.
func verdicts(out obj) []string {
	rows := make([]string, 0, len(out["items"].([]any)))
	for _, row := range out["items"].([]any) {
		row := row.(obj)
		left, _ := row["left"].(obj)
		right, _ := row["right"].(obj)
		text := fmt.Sprintf("%v:%v-%v", row["status"], textOf(left["id"]), textOf(right["id"]))
		if reason := row["reason"]; reason != nil {
			text += fmt.Sprintf(" %v", reason)
		}
		rows = append(rows, text)
	}
	return rows
}

func TestReconcile(t *testing.T) {
	rec := func(id string, amount any, date string, more ...string) obj {
		out := obj{"id": id, "amount": amount, "date": date}
		for i := 0; i+1 < len(more); i += 2 {
			out[more[i]] = more[i+1]
		}
		return out
	}
	tests := map[string]struct {
		left, right list
		more        obj
		want        []string
	}{
		"another date, within the days allowed": {
			list{rec("a", 100, "2026-12-01"), rec("b", 50.1, "2026-12-01")}, list{rec("x", 50.1, "2026-12-05"), rec("y", 100.0, "2026-12-03")}, nil,
			[]string{"matched:a-y", "leftOnly:b-", "rightOnly:-x"},
		},
		"another amount, within the tolerance": {
			list{rec("a", 100, "2026-12-01"), rec("b", 200, "2026-12-01")}, list{rec("x", 95.01, "2026-12-01"), rec("y", 189, "2026-12-01")}, obj{"tolerancePercent": 5},
			[]string{"matched:a-x", "leftOnly:b-", "rightOnly:-y"},
		},
		"a tolerance on its edge": {
			list{rec("a", 0.3, "2026-12-01")}, list{rec("x", 0.1, "2026-12-01")}, obj{"tolerance": 0.2},
			[]string{"matched:a-x"},
		},
		"the best pair is not broken to make another one": {
			list{rec("late", 10, "2026-12-01"), rec("same", 10, "2026-12-03")}, list{rec("x", 10, "2026-12-03"), rec("y", 10, "2026-12-06")}, nil,
			[]string{"leftOnly:late-", "review:same-x alternatives", "rightOnly:-y"},
		},
		"as many pairs as possible when they are equally good": {
			list{rec("a", 10, "2026-12-02"), rec("b", 10, "2026-12-04")}, list{rec("x", 10, "2026-12-03"), rec("y", 10, "2026-12-01")}, obj{"days": 1},
			[]string{"review:a-y alternatives", "review:b-x alternatives"},
		},
		"two of the same need a person": {
			list{rec("a", 10, "2026-12-02"), rec("b", 10, "2026-12-02")}, list{rec("x", 10, "2026-12-02")}, nil,
			[]string{"review:a-x alternatives", "leftOnly:b-"},
		},
		"unless the text tells them apart": {
			list{rec("a", 10, "2026-12-02", "name", "Bruno Lima"), rec("b", 10, "2026-12-02", "name", "João Souza")},
			list{rec("x", 10, "2026-12-02", "memo", "PIX RECEBIDO JOAO SOUZA"), rec("y", 10, "2026-12-02", "memo", "PIX RECEBIDO BRUNO LIMA")},
			obj{"text": obj{"left": "name", "right": "memo"}},
			[]string{"matched:a-y", "matched:b-x"},
		},
		"the same key matches, and shows what differs": {
			list{rec("a", 10, "2026-12-02", "ref", "1"), rec("b", 20, "2026-12-02", "ref", "2"), rec("c", 30, "2026-12-02", "ref", "3")},
			list{rec("x", 15, "2026-12-02", "ref", "1"), rec("y", 20, "2026-12-20", "ref", "2"), rec("z", 30, "2026-12-02", "ref", "3")},
			obj{"key": "ref"},
			[]string{"review:a-x amount", "review:b-y date", "matched:c-z"},
		},
		"two different keys never match, one missing key can": {
			list{rec("a", 10, "2026-12-02", "ref", "1"), rec("b", 20, "2026-12-02")}, list{rec("x", 10, "2026-12-02", "ref", "9"), rec("y", 20, "2026-12-02", "ref", "2")},
			obj{"key": "ref"},
			[]string{"leftOnly:a-", "matched:b-y", "rightOnly:-x"},
		},
		"without an amount or a date": {
			list{rec("a", nil, "2026-12-02"), rec("b", 5, "")}, list{rec("x", 5, "2026-12-02")}, nil,
			[]string{"leftOnly:a- missingValue", "leftOnly:b- missingValue", "rightOnly:-x"},
		},
		"nothing on one side": {list{}, list{rec("x", 5, "2026-12-02")}, nil, []string{"rightOnly:-x"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			input := obj{"left": tt.left, "right": tt.right, "amount": "amount", "date": "date"}
			for k, v := range tt.more {
				input[k] = v
			}

			out := analysisCall(t, ReconcileFunctionID, input)

			assert.Equal(t, tt.want, verdicts(out))
			assert.Equal(t, len(tt.want), out["count"])
		})
	}
}

func TestReconcile_TotalsExplainTheDifference(t *testing.T) {
	out := analysisCall(t, ReconcileFunctionID, obj{
		"left":   list{obj{"total": 100}, obj{"total": 30.1}, obj{"total": 7}},
		"right":  list{obj{"value": 97.5}, obj{"value": 30.1}, obj{"value": 0.2}},
		"amount": obj{"left": "total", "right": "value"}, "tolerancePercent": 3,
	})

	assert.Equal(t, obj{"left": 137.1, "right": 127.8, "difference": -9.3, "leftOnly": 7.0, "rightOnly": 0.2, "pairDifference": -2.5}, out["totals"])
	assert.Equal(t, 2, out["matched"])
	assert.InDelta(t, -2.5, out["items"].([]any)[0].(obj)["amountDifference"], 0)
}

// Pairs are hidden among others, and one in ten records has none. Few of the pairs reported as sure may be wrong.
func TestReconcile_FindsHiddenPairs(t *testing.T) {
	tests := map[string]struct {
		fee, tolerance float64
		sure           int
	}{
		"equal amounts": {0, 0, 3500},
		// A tolerance of 1% lets many strangers in, so most pairs go to review.
		"a fee of 1%": {0.01, 1.01, 1000},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			random := rand.New(rand.NewPCG(3, 4)) // #nosec G404 -- test data
			left, right := list{}, list{}
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			for i := range 5000 {
				amount := float64(1000+random.IntN(500000)) / 100
				at := start.AddDate(0, 0, random.IntN(300))
				if i%10 != 0 {
					left = append(left, obj{"id": i, "amount": amount, "date": at.Format(time.DateOnly)})
				}
				if i%10 != 1 {
					right = append(right, obj{"id": i, "amount": math.Round(amount*100*(1-tt.fee)) / 100, "date": at.AddDate(0, 0, random.IntN(3)).Format(time.DateOnly)})
				}
			}
			random.Shuffle(len(right), func(i, j int) { right[i], right[j] = right[j], right[i] })

			out := analysisCall(t, ReconcileFunctionID, obj{"left": left, "right": right, "amount": "amount", "date": "date", "days": 2, "tolerancePercent": tt.tolerance})

			seen, sure, wrong := 0, 0, 0
			for _, row := range out["items"].([]any) {
				row := row.(obj)
				l, r := row["left"], row["right"]
				if l == nil || r == nil {
					continue
				}
				seen++
				if row["status"] == "matched" {
					sure++
					if r.(obj)["id"] != l.(obj)["id"] {
						wrong++
					}
				}
			}
			t.Logf("%d pairs, %d sure, %d of them wrong", seen, sure, wrong)
			assert.Greater(t, sure, tt.sure)
			assert.Less(t, float64(wrong), 0.02*float64(sure))
			assert.Equal(t, len(left)+len(right)-seen, out["count"], "every record appears once")
		})
	}
}

// Many payments of the same price are the worst case for the search.
func TestReconcile_ManyEqualAmounts(t *testing.T) {
	left, right := make(list, 0, 1500), make(list, 0, 1500)
	for i := range 1500 {
		left = append(left, obj{"amount": 29.9, "date": "2026-12-01"})
		if i < 1400 {
			right = append(right, obj{"amount": 29.9, "date": "2026-12-02"})
		}
	}
	begin := time.Now()

	out := analysisCall(t, ReconcileFunctionID, obj{"left": left, "right": right, "amount": "amount", "date": "date"})

	assert.Equal(t, 1400, out["review"])
	assert.Equal(t, 100, out["leftOnly"])
	assert.Less(t, time.Since(begin), 20*time.Second)
}

func purchases() list {
	items := make(list, 0, 24)
	for i := range 12 {
		items = append(items, obj{"supplier": "North", "total": 100 + i%4*5, "rate": 18, "date": fmt.Sprintf("2026-%02d-10", i+1)})
		items = append(items, obj{"supplier": "South", "total": 1000 + i%3*50, "rate": 12, "date": fmt.Sprintf("2026-%02d-10", i+1)})
	}
	return items
}

func TestAnomalies(t *testing.T) {
	items := append(purchases(),
		obj{"id": "high", "supplier": "North", "total": 1000, "rate": 18},
		obj{"id": "rate", "supplier": "South", "total": 1050, "rate": 18},
		obj{"id": "both", "supplier": "South", "total": 100, "rate": 17},
		obj{"id": "new", "supplier": "West", "total": 1},
	)

	out := analysisCall(t, AnomaliesFunctionID, obj{"items": items, "fields": list{"total", "rate"}, "groupBy": "supplier"})

	found := out["items"].([]any)
	require.Len(t, found, 3)
	high := found[0].(obj)
	assert.Equal(t, "high", high["id"])
	why := high["anomalies"].([]any)[0].(obj)
	assert.Equal(t, "total", why["field"])
	assert.Equal(t, "high", why["direction"])
	assert.InDelta(t, 110, why["typical"], 0)
	assert.Equal(t, 13, why["history"])
	assert.Contains(t, why["reason"], "total is 1000, more than the limit of ")
	assert.Equal(t, "rate", found[1].(obj)["id"], "18% is normal for North, not for South")
	assert.Len(t, found[2].(obj)["anomalies"], 2)
	assert.Equal(t, 1, out["notJudged"])
	assert.Equal(t, []any{obj{"group": obj{"supplier": "West"}, "field": "total", "history": 1}}, out["smallGroups"])
	assert.Equal(t, 1, out["missing"])
}

func TestAnomalies_SinceComparesWithThePast(t *testing.T) {
	items := append(purchases(), obj{"supplier": "North", "total": 400, "rate": 18, "date": "2027-01-10"}, obj{"supplier": "North", "total": 105, "rate": 7, "date": "2027-01-11"})

	out := analysisCall(t, AnomaliesFunctionID, obj{"items": items, "fields": list{"total", "rate"}, "groupBy": "supplier", "date": "date", "since": "2027-01-01"})

	require.Len(t, out["items"], 2)
	assert.Equal(t, 4, out["checked"])
	why := out["items"].([]any)[1].(obj)["anomalies"].([]any)[0].(obj)
	assert.Equal(t, "rate", why["field"])
	assert.Nil(t, why["score"], "the rate never changed before")
	assert.Equal(t, 12, why["history"], "only earlier items say what is normal")
}

func TestAnomalies_RatioSuitsSpending(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6)) // #nosec G404 -- test data
	items := make(list, 0, 2000)
	for range 2000 {
		items = append(items, obj{"total": math.Exp(4 + random.NormFloat64())})
	}
	input := obj{"items": items, "fields": "total"}

	difference := analysisCall(t, AnomaliesFunctionID, input)
	input["scale"] = "ratio"
	ratio := analysisCall(t, AnomaliesFunctionID, input)

	assert.Greater(t, difference["count"], 100, "amounts with a long tail look unusual one by one")
	assert.Less(t, ratio["count"], 5)
}

func TestAnomalies_MinChange(t *testing.T) {
	items := append(purchases(), obj{"supplier": "South", "rate": 12.1}, obj{"supplier": "South", "rate": 14})

	out := analysisCall(t, AnomaliesFunctionID, obj{"items": items, "fields": "rate", "groupBy": "supplier", "minChange": 5})

	require.Len(t, out["items"], 1)
	assert.Equal(t, 14, out["items"].([]any)[0].(obj)["rate"])
}

// monthly makes one item per month from January 2024 on.
func monthly(n int, value func(i int) float64) list {
	items := make(list, 0, n)
	for i := range n {
		items = append(items, obj{"date": time.Date(2024, time.Month(i+1), 15, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), "total": value(i)})
	}
	return items
}

func only(t *testing.T, out obj) obj {
	t.Helper()
	require.Len(t, out["series"], 1)
	return out["series"].([]any)[0].(obj)
}

func codes(one obj) []string {
	out := make([]string, 0, len(one["warnings"].([]any)))
	for _, w := range one["warnings"].([]any) {
		out = append(out, w.(obj)["code"].(string))
	}
	return out
}

func TestForecast_FindsTheSeason(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 8)) // #nosec G404 -- test data
	truth := func(i int) float64 { return 1000 + 10*float64(i) + 200*math.Sin(2*math.Pi*float64(i)/12) }
	items := monthly(48, func(i int) float64 { return truth(i) + 20*random.NormFloat64() })

	out := analysisCall(t, ForecastFunctionID, obj{"items": items, "date": "date", "field": "total", "periods": 6})

	assert.Equal(t, true, out["enough"])
	assert.Equal(t, "normal", out["confidence"])
	one := only(t, out)
	assert.Contains(t, one["method"], "season")
	assert.Less(t, one["typicalErrorPercent"], 6.0)
	require.Len(t, out["items"], 6)
	for h, row := range out["items"].([]any) {
		row := row.(obj)
		assert.InDelta(t, truth(48+h), row["value"], 80)
		assert.Less(t, row["low"], row["value"])
		assert.Greater(t, row["high"], row["value"])
	}
	assert.Equal(t, "2028-01-01", out["items"].([]any)[0].(obj)["date"])
}

func TestForecast_SaysWhenTheHistoryIsShort(t *testing.T) {
	flat := func(i int) float64 { return 100 + float64(i%3) }

	none := analysisCall(t, ForecastFunctionID, obj{"items": monthly(5, flat), "date": "date", "field": "total"})
	assert.Equal(t, false, none["enough"])
	assert.Equal(t, "none", none["confidence"])
	assert.Empty(t, none["items"], "no number is better than a guess")
	assert.Equal(t, []string{"shortHistory"}, codes(only(t, none)))

	far := analysisCall(t, ForecastFunctionID, obj{"items": monthly(18, flat), "date": "date", "field": "total", "periods": 12})
	assert.Equal(t, false, far["enough"], "18 months do not say much about the next 12")

	low := analysisCall(t, ForecastFunctionID, obj{"items": monthly(18, flat), "date": "date", "field": "total"})
	assert.Equal(t, "low", low["confidence"])
	assert.Contains(t, codes(only(t, low)), "noSeason")
	assert.Len(t, low["items"], 3)
}

// In 80 of 100 cases the real number should be inside the margin.
func TestForecast_MarginsHoldWhatTheyPromise(t *testing.T) {
	random := rand.New(rand.NewPCG(9, 10)) // #nosec G404 -- test data
	inside, all := 0, 0
	for range 150 {
		walk, values := 500.0, make([]float64, 33)
		for i := range values {
			walk += 10 * random.NormFloat64()
			values[i] = walk + 10*random.NormFloat64()
		}
		out := analysisCall(t, ForecastFunctionID, obj{"items": monthly(30, func(i int) float64 { return values[i] }), "date": "date", "field": "total"})
		for h, row := range out["items"].([]any) {
			row := row.(obj)
			all++
			if values[30+h] >= row["low"].(float64) && values[30+h] <= row["high"].(float64) {
				inside++
			}
		}
	}
	share := float64(inside) / float64(all)
	t.Logf("%.0f%% inside", 100*share)
	assert.InDelta(t, 0.8, share, 0.08)
}

func TestForecast_UnfinishedPeriods(t *testing.T) {
	items := list{}
	last := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for d := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC); !d.After(last); d = d.AddDate(0, 0, 1) {
		items = append(items, obj{"date": d.Format(time.DateOnly), "total": 10})
	}
	input := obj{"items": items, "date": "date", "field": "total", "periods": 1}

	out := analysisCall(t, ForecastFunctionID, input)
	first := out["items"].([]any)[0].(obj)
	assert.Equal(t, "2026-12-01", first["date"], "December is forecast, not used as a bad month")
	assert.InDelta(t, 304, first["value"], 8)
	assert.Contains(t, codes(only(t, out)), "unfinishedPeriod")

	input["until"] = "2026-12-31"
	out = analysisCall(t, ForecastFunctionID, input)
	assert.Equal(t, "2027-01-01", out["items"].([]any)[0].(obj)["date"])
	assert.NotContains(t, codes(only(t, out)), "unfinishedPeriod")

	input["until"] = "2026-11-15"
	out = analysisCall(t, ForecastFunctionID, input)
	assert.Equal(t, "2026-11-01", out["items"].([]any)[0].(obj)["date"])
}

func TestForecast_ASeriesThatStoppedHasZeros(t *testing.T) {
	items := list{}
	for i, item := range monthly(24, func(int) float64 { return 100 }) {
		item := item.(obj)
		items = append(items, obj{"date": item["date"], "total": 100, "product": "sold"})
		if i < 12 {
			items = append(items, obj{"date": item["date"], "total": 100, "product": "stopped"})
		}
	}

	out := analysisCall(t, ForecastFunctionID, obj{"items": items, "date": "date", "field": "total", "groupBy": "product", "periods": 1})

	rows := out["items"].([]any)
	require.Len(t, rows, 2)
	assert.InDelta(t, 100, rows[0].(obj)["value"], 0.01)
	assert.Equal(t, "stopped", rows[1].(obj)["product"])
	assert.Equal(t, "2026-01-01", rows[1].(obj)["date"])
	assert.InDelta(t, 0, rows[1].(obj)["value"], 20)
}

func TestForecast_Operations(t *testing.T) {
	items := make(list, 0, 72)
	for _, item := range monthly(24, func(int) float64 { return 10 }) {
		date := item.(obj)["date"].(string)
		items = append(items, obj{"date": date + "T10:00:00Z", "total": 10}, obj{"date": date + "T09:00:00Z", "total": 30}, obj{"date": date[:8] + "20", "total": 50})
	}
	for op, want := range map[string]float64{"sum": 90, "count": 3, "avg": 30, "last": 50} {
		out := analysisCall(t, ForecastFunctionID, obj{"items": items, "date": "date", "field": "total", "op": op})
		assert.InDelta(t, want, out["items"].([]any)[0].(obj)["value"], 0.01, op)
	}
}

func TestForecast_Weeks(t *testing.T) {
	items := make(list, 0, 156)
	begin := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC) // a Monday
	for i := range 156 {
		items = append(items, obj{"date": begin.AddDate(0, 0, 7*i+i%7).Format(time.DateOnly), "total": 100 + 30*math.Sin(2*math.Pi*float64(i)/52) + float64(i*7%5)})
	}
	start := time.Now()

	out := analysisCall(t, ForecastFunctionID, obj{"items": items, "date": "date", "field": "total", "every": "week", "until": begin.AddDate(0, 0, 7*156-1).Format(time.DateOnly)})

	t.Log(time.Since(start))
	assert.Equal(t, begin.AddDate(0, 0, 7*156).Format(time.DateOnly), out["items"].([]any)[0].(obj)["date"])
	assert.Less(t, time.Since(start), 20*time.Second)
}

// The files of rows of an earlier node give the same answer as values.
func TestAnalysis_Files(t *testing.T) {
	store := newFiles()
	items := purchases()
	items = append(items, obj{"supplier": "North", "total": 900, "rate": 18, "date": "2026-12-11"})
	ref := writeRows(t, store, "in.gz", items)
	tests := map[string]struct {
		fn    string
		files obj
		input obj
	}{
		"reconcile": {ReconcileFunctionID, obj{"left": "leftFile", "right": "rightFile"}, obj{"amount": "total", "date": "date"}},
		"anomalies": {AnomaliesFunctionID, obj{"items": "rowsFile"}, obj{"fields": "total", "groupBy": "supplier"}},
		"forecast":  {ForecastFunctionID, obj{"items": "rowsFile"}, obj{"date": "date", "field": "total", "groupBy": "supplier", "until": "2026-12-31"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			asValues, asFiles := obj{}, obj{}
			for k, v := range tt.input {
				asValues[k], asFiles[k] = v, v
			}
			for list, file := range tt.files {
				asValues[list], asFiles[file.(string)] = items, ref
			}
			pkg := NewAnalysis(store)
			want := call(t, pkg, tt.fn, asValues)
			require.Equal(t, workflow.FunctionSuccess, want.Status, "%v", want.Data)

			got := call(t, pkg, tt.fn, asFiles)
			require.Equal(t, workflow.FunctionSuccess, got.Status, "%v", got.Data)
			assert.JSONEq(t, asJSON(t, want.Data), asJSON(t, got.Data))

			if tt.fn == ForecastFunctionID {
				return
			}
			asFiles["output"] = "file"
			got = call(t, pkg, tt.fn, asFiles)
			require.Equal(t, workflow.FunctionSuccess, got.Status, "%v", got.Data)
			assert.JSONEq(t, asJSON(t, want.Data["items"]), asJSON(t, readRows(t, store, got.Data["rowsFile"])))
		})
	}
}

func TestAnalysis_Errors(t *testing.T) {
	one := list{obj{"total": 1, "date": "01/12/2026", "supplier": "x", "anomalies": 1}}
	tests := map[string]struct {
		fn    string
		input obj
		want  string
	}{
		"no amount":          {ReconcileFunctionID, obj{"left": one, "right": one}, "amount is required"},
		"one side of a pair": {ReconcileFunctionID, obj{"left": one, "right": one, "amount": obj{"left": "total"}}, "{left, right}"},
		"date to convert":    {ReconcileFunctionID, obj{"left": one, "right": one, "amount": "total", "date": "date"}, "use convert first"},
		"negative tolerance": {ReconcileFunctionID, obj{"left": one, "right": one, "amount": "total", "tolerance": -1}, "at least 0"},
		"no fields":          {AnomaliesFunctionID, obj{"items": one}, "fields needs"},
		"ratio of zero":      {AnomaliesFunctionID, obj{"items": list{obj{"total": 0}}, "fields": "total", "scale": "ratio"}, "above 0"},
		"since alone":        {AnomaliesFunctionID, obj{"items": one, "fields": "total", "since": "2026-12-01"}, "together"},
		"field that exists":  {AnomaliesFunctionID, obj{"items": append(purchases(), obj{"supplier": "North", "total": 9999, "anomalies": 1}), "fields": "total", "groupBy": "supplier"}, "set as"},
		"no field":           {ForecastFunctionID, obj{"items": one, "date": "date"}, "date and field are required"},
		"nothing to use":     {ForecastFunctionID, obj{"items": list{obj{"total": 1}}, "date": "date", "field": "total"}, "no item has both"},
		"level":              {ForecastFunctionID, obj{"items": one, "date": "date", "field": "total", "level": 100}, "at most 99"},
		"group named value":  {ForecastFunctionID, obj{"items": one, "date": "date", "field": "total", "groupBy": "a.value"}, "cannot write a field value"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := call(t, NewAnalysis(nil), tt.fn, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}
