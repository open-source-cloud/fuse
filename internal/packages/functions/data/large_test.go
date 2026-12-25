package data

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	obj  = map[string]any
	list = []any
)

func newFiles() *files.Store { return files.New(objectstore.NewMemoryObjectStore()) }

// call runs a function and waits for it when it answers later.
func call(t *testing.T, pkg *workflow.Package, fn string, input obj) workflow.FunctionOutput {
	t.Helper()
	in, err := workflow.NewFunctionInputWith(maps.Clone(input))
	require.NoError(t, err)
	later := make(chan workflow.FunctionOutput, 1)
	info := &workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: in, Finish: func(o workflow.FunctionOutput) { later <- o }}
	for _, f := range pkg.Functions {
		if f.ID == fn {
			result, err := f.Function(info)
			require.NoError(t, err)
			if result.Async {
				return <-later
			}
			return result.Output
		}
	}
	t.Fatalf("function %s not found", fn)
	return workflow.FunctionOutput{}
}

func writeRows(t *testing.T, store *files.Store, key string, rows list) obj {
	t.Helper()
	ref, err := rowfile.Write(t.Context(), store, key, "", func(add func(any) error) error {
		for _, row := range rows {
			if err := add(row); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err)
	return ref.Output()
}

func readRows(t *testing.T, store *files.Store, output any) list {
	t.Helper()
	ref, err := rowfile.ParseRef(output)
	require.NoError(t, err)
	rows := list{}
	require.NoError(t, rowfile.Read(context.Background(), store, ref, 0, func(_ int, row map[string]any) error {
		rows = append(rows, row)
		return nil
	}))
	assert.Len(t, rows, ref.Count)
	return rows
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func sales(n int) list {
	rows := make(list, n)
	for i := range rows {
		row := obj{"id": i, "city": fmt.Sprintf("city %d", i*7%5), "month": fmt.Sprintf("m%d", i%3), "amount": float64(i*37%100) / 10, "tags": list{"x", i}}
		if i%4 == 0 {
			row["note"] = "n"
		}
		rows[i] = row
	}
	return rows
}

// Every function gives the same answer for values and for files, in and out.
func TestLarge_FilesGiveTheSameAsValues(t *testing.T) {
	rows := sales(60)
	store := newFiles()
	ref := writeRows(t, store, "in.gz", rows)
	cities := list{obj{"city": "city 1", "state": "PR"}, obj{"city": "city 9", "state": "SP"}}
	citiesRef := writeRows(t, store, "cities.gz", cities)
	tests := map[string]struct {
		fn    string
		input obj
	}{
		"map":           {MapFunctionID, obj{"fields": obj{"double": "item.amount * 2", "at": "index"}}},
		"map errors":    {MapFunctionID, obj{"fields": obj{"n": "len(item.note)"}, "onError": "skip"}},
		"filter":        {FilterFunctionID, obj{"expression": "item.amount > 5"}},
		"pick":          {PickFunctionID, obj{"fields": list{"id", "tags.1"}, "rename": obj{"id": "code"}}},
		"convert":       {ConvertFunctionID, obj{"fields": list{obj{"field": "id", "type": "string"}}}},
		"sort":          {SortFunctionID, obj{"by": list{"city", obj{"field": "amount", "order": "desc"}}}},
		"unique":        {UniqueFunctionID, obj{"by": list{"city", "month"}}},
		"unique last":   {UniqueFunctionID, obj{"by": "city", "keep": "last"}},
		"unique whole":  {UniqueFunctionID, obj{}},
		"aggregate":     {AggregateFunctionID, obj{"groupBy": "city", "values": list{obj{"op": "sum", "field": "amount"}, obj{"op": "list", "field": "id"}, obj{"op": "countDistinct", "field": "month"}, obj{"op": "last"}}}},
		"aggregate all": {AggregateFunctionID, obj{"values": list{obj{"op": "avg", "field": "amount"}}}},
		"explode":       {ExplodeFunctionID, obj{"field": "tags", "as": "tag"}},
		"pivot":         {PivotFunctionID, obj{"groupBy": "city", "column": "month", "field": "amount"}},
		"unpivot":       {UnpivotFunctionID, obj{"fields": list{"month", "note"}}},
		"window":        {WindowFunctionID, obj{"groupBy": "city", "values": list{obj{"op": "movingAvg", "field": "amount", "size": 3}, obj{"op": "previous", "field": "month"}}}},
		"fill":          {FillFunctionID, obj{"fields": "note", "value": "none"}},
		"fill previous": {FillFunctionID, obj{"fields": "note", "method": "previous", "groupBy": "city"}},
		"sample":        {SampleFunctionID, obj{"size": 7, "seed": 3}},
		"slice":         {SliceFunctionID, obj{"offset": 5, "limit": 9}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			pkg := New(nil, store)
			small, inFile, both := maps.Clone(tt.input), maps.Clone(tt.input), maps.Clone(tt.input)
			small["items"], inFile["rowsFile"], both["rowsFile"], both["output"] = rows, ref, ref, "file"

			want := call(t, pkg, tt.fn, small)
			values := call(t, pkg, tt.fn, inFile)
			file := call(t, pkg, tt.fn, both)

			for _, out := range []workflow.FunctionOutput{want, values, file} {
				require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
				assert.Equal(t, want.Data["count"], out.Data["count"])
				assert.Equal(t, want.Data["errorCount"], out.Data["errorCount"])
			}
			assert.JSONEq(t, asJSON(t, want.Data["items"]), asJSON(t, values.Data["items"]))
			assert.NotContains(t, file.Data, "items")
			assert.JSONEq(t, asJSON(t, want.Data["items"]), asJSON(t, readRows(t, store, file.Data["rowsFile"])))
		})
	}
	for _, kind := range []string{joinInner, joinLeft, joinRight, joinFull, joinAnti} {
		t.Run("join "+kind, func(t *testing.T) {
			pkg := New(nil, store)
			want := call(t, pkg, JoinFunctionID, obj{"left": rows, "right": cities, "on": "city", "type": kind})
			file := call(t, pkg, JoinFunctionID, obj{"leftFile": ref, "rightFile": citiesRef, "on": "city", "type": kind, "output": "file"})

			require.Equal(t, workflow.FunctionSuccess, file.Status, "%v", file.Data)
			assert.JSONEq(t, asJSON(t, want.Data["items"]), asJSON(t, readRows(t, store, file.Data["rowsFile"])))
			for _, name := range []string{"matched", "leftOnly", "rightOnly"} {
				assert.Equal(t, want.Data[name], file.Data[name], name)
			}
		})
	}
	t.Run("concat", func(t *testing.T) {
		out := call(t, New(nil, store), ConcatFunctionID, obj{"rowsFiles": list{ref, citiesRef}, "output": "file"})
		require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
		assert.JSONEq(t, asJSON(t, append(append(list{}, rows...), cities...)), asJSON(t, readRows(t, store, out.Data["rowsFile"])))
	})
}

func TestLarge_Errors(t *testing.T) {
	store := newFiles()
	ref := writeRows(t, store, "in.gz", sales(3))
	tests := map[string]struct {
		fn    string
		input obj
		want  string
	}{
		"both inputs":        {SortFunctionID, obj{"items": list{}, "rowsFile": ref}, "not both"},
		"not a reference":    {SortFunctionID, obj{"rowsFile": "in.gz"}, rowfile.ErrBadRef.Error()},
		"missing file":       {SortFunctionID, obj{"rowsFile": obj{"file": "gone", "format": "jsonl"}}, "gone"},
		"bad output":         {SortFunctionID, obj{"rowsFile": ref, "output": "csv"}, rowfile.ErrBadOutput.Error()},
		"values in a file":   {MapFunctionID, obj{"rowsFile": ref, "expression": "item.id", "output": "file", "file": "half.gz"}, "holds objects"},
		"the row that fails": {MapFunctionID, obj{"rowsFile": ref, "expression": "item.tags[index]"}, "item 2"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out := call(t, New(nil, store), tt.fn, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
	exists, err := store.Exists(t.Context(), "half.gz")
	require.NoError(t, err)
	assert.False(t, exists, "a node that fails leaves no file")
}

func largeRun(t *testing.T, store *files.Store, input obj) *run {
	t.Helper()
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	r := newRun(t.Context(), in)
	r.files, r.large, r.state, r.outputKey = store, true, newBudget(), "out.gz"
	return r
}

func TestLarge_MemoryIsBounded(t *testing.T) {
	store := newFiles()
	ref := writeRows(t, store, "in.gz", sales(200))
	tests := map[string]struct {
		fn    func(*run) (map[string]any, error)
		input obj
	}{
		"groups":   {aggregateItems, obj{"groupBy": "id", "values": list{obj{"op": "count"}}}},
		"list":     {aggregateItems, obj{"values": list{obj{"op": "list"}}}},
		"distinct": {aggregateItems, obj{"values": list{obj{"op": "countDistinct", "field": "id"}}}},
		"pivot":    {pivotItems, obj{"groupBy": "id", "column": "month", "field": "amount"}},
		"window":   {windowItems, obj{"groupBy": "id", "values": list{obj{"op": "rowNumber"}}}},
		"fill":     {fillItems, obj{"groupBy": "id", "fields": "note", "method": "previous"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tt.input["rowsFile"] = ref
			r := largeRun(t, store, tt.input)
			r.state = budget{values: 100, text: 10_000}

			_, err := tt.fn(r)

			require.ErrorIs(t, err, ErrStateTooLarge)
		})
	}
	t.Run("right side of a join", func(t *testing.T) {
		r := largeRun(t, store, obj{"leftFile": ref, "rightFile": ref, "on": "id"})
		r.state = budget{values: 100, text: 10_000}

		_, err := joinItems(r)

		require.ErrorIs(t, err, ErrStateTooLarge)
	})
}

// Parts this small make the sorter go to disk, and join its parts, many times.
func TestSorter_PartsOnDisk(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	store := newFiles()
	rows := make(list, 5000)
	for i := range rows {
		rows[i] = obj{"id": i, "k": i * 7919 % 50}
	}
	r := largeRun(t, store, obj{"rowsFile": writeRows(t, store, "in.gz", rows), "by": list{obj{"field": "k", "order": "desc"}}})
	items, err := r.itemsSource()
	require.NoError(t, err)
	fields, err := r.sortFields()
	require.NoError(t, err)

	out, err := newSorter(r, fields, 2000).sort(items)

	require.NoError(t, err)
	sorted := readRows(t, store, out["rowsFile"])
	require.Len(t, sorted, len(rows))
	for i := 1; i < len(sorted); i++ {
		a, b := sorted[i-1].(obj), sorted[i].(obj)
		inOrder := a["k"].(int64) > b["k"].(int64) || (a["k"] == b["k"] && a["id"].(int64) < b["id"].(int64))
		require.True(t, inOrder, "%v before %v", a, b)
	}
	left, err := os.ReadDir(os.Getenv("TMPDIR"))
	require.NoError(t, err)
	assert.Empty(t, left, "temporary files are deleted")
}
