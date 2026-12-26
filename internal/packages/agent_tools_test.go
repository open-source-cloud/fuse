package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/packages/functions/debug"
	"github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/sheet"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/packages/functions/whatsapp"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRegistry builds an isolated registry (not the NewPackageRegistry global)
// populated with the real system + logic packages and a fake ai package.
func newTestRegistry(t *testing.T) Registry {
	t.Helper()
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(system.New())
	reg.Register(logic.New())

	// A stand-in ai package so we can assert the whole ai package is excluded
	// without constructing the real one (which needs a provider + tool registry).
	fakeAi := workflow.NewPackage(ai.PackageID,
		workflow.NewFunction("chat", workflow.FunctionMetadata{
			Transport: transport.Internal,
			Input:     workflow.InputMetadata{CustomParameters: false},
		}, func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	)
	reg.Register(fakeAi)
	return reg
}

func toolIDSet(tools []ai.ToolDescriptor) map[string]ai.ToolDescriptor {
	out := make(map[string]ai.ToolDescriptor, len(tools))
	for _, tl := range tools {
		out[tl.FunctionID] = tl
	}
	return out
}

func TestListTools_IncludesSyncSchemaFunctionsOnly(t *testing.T) {
	t.Parallel()

	adapter := NewAgentToolRegistry(newTestRegistry(t))
	byID := toolIDSet(adapter.ListTools())

	// Included: synchronous, declared-parameter functions.
	assert.Contains(t, byID, "fuse/pkg/logic/sum")
	assert.Contains(t, byID, "fuse/pkg/logic/rand")

	// Only when the node names them: the slow tools the engine runs for the agent.
	assert.True(t, byID[system.SleepFullFunctionID].OptIn)
	assert.True(t, byID[system.WaitFullFunctionID].Slow)
	// Excluded: a model must not choose which workflow runs, and foreach is for graphs.
	assert.NotContains(t, byID, system.SubWorkflowFullFunctionID)
	assert.NotContains(t, byID, system.ForEachFullFunctionID)
	// Excluded: async (timer) and schemaless (if), and the whole ai package.
	assert.NotContains(t, byID, "fuse/pkg/logic/timer")
	assert.NotContains(t, byID, "fuse/pkg/logic/if")
	assert.NotContains(t, byID, "fuse/pkg/ai/chat")
}

func TestListTools_DescriptorShape(t *testing.T) {
	t.Parallel()

	adapter := NewAgentToolRegistry(newTestRegistry(t))
	sum, ok := toolIDSet(adapter.ListTools())["fuse/pkg/logic/sum"]
	require.True(t, ok)

	assert.Equal(t, "fuse__pkg__logic__sum", sum.MangledName)
	assert.Equal(t, "object", sum.Parameters["type"])
	props, ok := sum.Parameters["properties"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, props, "values")
}

func TestInvokeTool_RunsSyncFunctionInline(t *testing.T) {
	t.Parallel()

	adapter := NewAgentToolRegistry(newTestRegistry(t))
	input, err := workflow.NewFunctionInputWith(map[string]any{"values": []float64{2, 3}})
	require.NoError(t, err)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", input)

	res, err := adapter.InvokeTool("fuse/pkg/logic/sum", execInfo)
	require.NoError(t, err)
	assert.False(t, res.Async, "a synchronous tool returns its result inline")
	assert.Equal(t, workflow.FunctionSuccess, res.Output.Status)
	assert.InDelta(t, 5.0, res.Output.Data["sum"], 0.0001)
}

func TestInvokeTool_UnknownFunctionReturnsError(t *testing.T) {
	t.Parallel()

	adapter := NewAgentToolRegistry(newTestRegistry(t))
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", nil)

	_, err := adapter.InvokeTool("does/not/exist", execInfo)
	require.Error(t, err)
}

func TestIsExposableTool_Predicate(t *testing.T) {
	t.Parallel()

	intl := &LoadedFunction{
		ID:       "fuse/pkg/logic/sum",
		Metadata: &FunctionMetadata{Transport: transport.Internal},
		Transport: transport.NewInternalFunctionTransport(func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	}
	assert.True(t, isExposableTool("fuse/pkg/logic/sum", intl))

	// schemaless
	custom := &LoadedFunction{
		ID:       "fuse/pkg/logic/if",
		Metadata: &FunctionMetadata{Transport: transport.Internal, Input: FunctionInputMetadata{CustomParameters: true}},
		Transport: transport.NewInternalFunctionTransport(func(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccess(), nil
		}),
	}
	assert.False(t, isExposableTool("fuse/pkg/logic/if", custom))

	// intercepted/async denylist
	assert.False(t, isExposableTool(system.SleepFullFunctionID, intl))

	// non-invocable (nil transport)
	noTransport := &LoadedFunction{ID: "x", Metadata: &FunctionMetadata{Transport: transport.Internal}}
	assert.False(t, isExposableTool("x", noTransport))

	// a worker function is called and awaited, so the agent can use it
	worker := &LoadedFunction{
		ID:        "browser/playwright/run",
		Metadata:  &FunctionMetadata{Transport: pkgtransport.HTTP},
		Transport: transport.NewHTTPFunctionTransport("http://browser-worker:9100", "browser/playwright", "run", nil),
	}
	assert.True(t, isExposableTool("browser/playwright/run", worker))

	// a worker function without an endpoint is metadata only
	assert.False(t, isExposableTool("y", &LoadedFunction{ID: "y", Metadata: &FunctionMetadata{Transport: pkgtransport.HTTP}}))
	// rest functions answer inline, so an agent can call them
	rest := &LoadedFunction{
		ID:        "petstore/listPets",
		Metadata:  &FunctionMetadata{Transport: pkgtransport.REST},
		Transport: transport.NewRESTFunctionTransport(&workflow.HTTPOperation{Method: "GET", Path: "/pets"}, nil),
	}
	assert.True(t, isExposableTool("petstore/listPets", rest))
}

func TestListTools_RESTFunctionsAreOptIn(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(workflow.NewPackage("petstore",
		workflow.NewFunction("listPets", workflow.FunctionMetadata{
			Transport: pkgtransport.REST,
			HTTP:      &workflow.HTTPOperation{BaseURL: "https://api.example.com", Method: "GET", Path: "/pets"},
		}, nil),
	))

	byID := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	require.Contains(t, byID, "petstore/listPets")
	assert.True(t, byID["petstore/listPets"].OptIn)
	assert.False(t, byID["fuse/pkg/logic/sum"].OptIn)
}

func TestListTools_DataFunctionsAreOptIn(t *testing.T) {
	reg := newTestRegistry(t)
	reg.Register(data.New(nil, nil))

	byID := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	require.Contains(t, byID, "fuse/pkg/data/join")
	assert.True(t, byID["fuse/pkg/data/join"].OptIn)
}

func TestListTools_NoMCPFunctions(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(mcp.New())

	byID := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	assert.NotContains(t, byID, mcp.PackageID+"/"+mcp.CallFunctionID)
	assert.NotContains(t, byID, mcp.PackageID+"/"+mcp.ListToolsFunctionID)
}

func TestListTools_NoSQLFunctions(t *testing.T) {
	t.Parallel()
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(sqlpkg.New(nil, nil))

	tools := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.QueryFunctionID)
	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.ExecFunctionID)
	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.CreateTableFunctionID)
	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.SaveRowsFunctionID)
	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.LoadRowsFunctionID)
	assert.NotContains(t, tools, sqlpkg.PackageID+"/"+sqlpkg.FindRowsFunctionID)
}

func TestListTools_NoHTTPDownload(t *testing.T) {
	t.Parallel()
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(http.New(nil))

	tools := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	assert.Contains(t, tools, http.PackageID+"/"+http.HTTPFunctionID)
	assert.NotContains(t, tools, http.PackageID+"/"+http.DownloadFunctionID)
}

func TestListTools_NoWhatsAppFunctions(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(whatsapp.New(whatsapp.Options{}))

	for id := range toolIDSet(NewAgentToolRegistry(reg).ListTools()) {
		assert.NotContains(t, id, whatsapp.PackageID)
	}
}

func TestBoundTool_SQLQueryWithDSNBound(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(sqlpkg.New(nil, nil))
	adapter := NewAgentToolRegistry(reg)
	queryID := sqlpkg.PackageID + "/" + sqlpkg.QueryFunctionID

	desc, err := adapter.BoundTool(queryID, []string{"driver", "dsn"})

	require.NoError(t, err)
	assert.Equal(t, ai.MangleToolName(queryID), desc.MangledName)
	props, ok := desc.Parameters["properties"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, props, "dsn", "bound inputs are hidden from the model")
	assert.NotContains(t, props, "driver")
	assert.Contains(t, props, "sql")
	assert.NotContains(t, props, "output", "a model cannot write files")
	assert.NotContains(t, props, "file")
}

func TestCSVReadTool_CannotWriteFiles(t *testing.T) {
	t.Parallel()
	store := files.New(objectstore.NewMemoryObjectStore())
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(sheet.New(store))
	adapter := NewAgentToolRegistry(reg)
	id := sheet.PackageID + "/" + sheet.CSVReadFunctionID

	for _, tool := range adapter.ListTools() {
		if tool.FunctionID == id {
			props, ok := tool.Parameters["properties"].(map[string]any)
			require.True(t, ok)
			assert.Contains(t, props, "content")
			assert.NotContains(t, props, "output")
			assert.NotContains(t, props, "rowsKey")
		}
	}
	input, err := workflow.NewFunctionInputWith(map[string]any{"content": "a\n1\n", "output": "file", "rowsKey": "important.csv"})
	require.NoError(t, err)
	result, err := adapter.InvokeTool(id, &workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})

	require.NoError(t, err)
	assert.Equal(t, 1, result.Output.Data["count"])
	assert.Contains(t, result.Output.Data, "rows")
	exists, err := store.Exists(t.Context(), "important.csv")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestWorkflowSteps(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(debug.New())
	reg.Register(http.New(nil))
	reg.Register(data.New(nil, nil))
	steps := toolIDSet(NewAgentToolRegistry(reg).WorkflowSteps())

	for _, id := range []string{"fuse/pkg/debug/nil", "fuse/pkg/logic/if", system.ForEachFullFunctionID, system.SleepFullFunctionID, "fuse/pkg/data/map"} {
		assert.Contains(t, steps, id)
	}
	for id := range steps {
		_, isFlow := flowSteps[id]
		assert.True(t, isFlow || isDataTool(id), "%s may act outside, so it must come from the tools of the agent", id)
	}
	assert.True(t, steps["fuse/pkg/logic/if"].OpenInputs)
	assert.Equal(t, []ai.WorkflowBranch{{Name: "done", Value: "done"}, {Name: "each", Value: "each"}}, steps[system.ForEachFullFunctionID].Branches)
	assert.Contains(t, steps[system.ForEachFullFunctionID].Outputs, "results")
	for _, name := range fileInputs {
		assert.NotContains(t, steps["fuse/pkg/data/map"].Parameters["properties"], name)
	}
}

func TestDataTools_CannotUseFiles(t *testing.T) {
	t.Parallel()
	store := files.New(objectstore.NewMemoryObjectStore())
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(data.New(nil, store))
	reg.Register(data.NewStats(store))
	reg.Register(data.NewAnalysis(store))
	adapter := NewAgentToolRegistry(reg)

	tools := adapter.ListTools()
	assert.Len(t, tools, 39)
	for _, tool := range tools {
		assert.True(t, tool.OptIn, tool.FunctionID)
		props, _ := tool.Parameters["properties"].(map[string]any)
		for _, name := range fileInputs {
			assert.NotContains(t, props, name, tool.FunctionID)
		}
	}
	input, err := workflow.NewFunctionInputWith(map[string]any{
		"items": []any{map[string]any{"a": 1}}, "by": "a", "output": "file", "file": "important.csv",
	})
	require.NoError(t, err)
	result, err := adapter.InvokeTool("fuse/pkg/data/sort", &workflow.ExecutionInfo{WorkflowID: "wf", ExecID: "e", Input: input})

	require.NoError(t, err)
	assert.False(t, result.Async)
	assert.Contains(t, result.Output.Data, "items")
	exists, err := store.Exists(t.Context(), "important.csv")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestBoundTool_Refusals(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(sqlpkg.New(nil, nil))
	reg.Register(whatsapp.New(whatsapp.Options{}))
	adapter := NewAgentToolRegistry(reg)

	_, err := adapter.BoundTool(sqlpkg.PackageID+"/"+sqlpkg.QueryFunctionID, []string{"driver"})
	require.ErrorIs(t, err, ErrNotBindable, "the dsn must be bound, the model may not write it")

	_, err = adapter.BoundTool(sqlpkg.PackageID+"/"+sqlpkg.ExecFunctionID, []string{"dsn"})
	require.ErrorIs(t, err, ErrNotBindable, "exec writes to the database and is never a tool")

	for id := range reg.(*MemoryRegistry).packages[whatsapp.PackageID].Functions {
		_, err = adapter.BoundTool(id, nil)
		require.ErrorIs(t, err, ErrNotBindable, id)
	}

	_, err = adapter.BoundTool(sqlpkg.PackageID+"/"+sqlpkg.QueryFunctionID, []string{"dsn", "nope"})
	require.ErrorContains(t, err, `no input "nope"`)

	_, err = adapter.BoundTool("fuse/pkg/missing/fn", []string{"x"})
	require.ErrorContains(t, err, "not found")
}

func TestBoundTool_OrdinaryToolCanBeBound(t *testing.T) {
	t.Parallel()
	adapter := NewAgentToolRegistry(newTestRegistry(t))

	desc, err := adapter.BoundTool("fuse/pkg/logic/sum", []string{"values"})

	require.NoError(t, err)
	props, _ := desc.Parameters["properties"].(map[string]any)
	assert.NotContains(t, props, "values")
}

func TestInvokeTool_SumReadsTheListTheModelSends(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		values  any
		wantErr bool
	}{
		{name: "list", values: []any{float64(2), float64(3)}},
		{name: "list as text", values: "[2, 3]"},
		{name: "text that is not a list", values: "two and three", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			adapter := NewAgentToolRegistry(newTestRegistry(t))
			input, err := workflow.NewFunctionInputWith(map[string]any{"values": tt.values})
			require.NoError(t, err)

			res, err := adapter.InvokeTool("fuse/pkg/logic/sum", workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", input))

			require.NoError(t, err)
			if tt.wantErr {
				assert.Equal(t, workflow.FunctionError, res.Output.Status)
				assert.Contains(t, res.Output.Data["error"], "not a number")
				return
			}
			assert.InDelta(t, 5.0, res.Output.Data["sum"], 0.0001)
		})
	}
}

func TestParseTextArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		declared string
		value    any
		want     any
	}{
		{name: "list", declared: "[]any", value: "[1]", want: []any{float64(1)}},
		{name: "array", declared: "array", value: `["a"]`, want: []any{"a"}},
		{name: "object", declared: "map", value: `{"a":1}`, want: map[string]any{"a": float64(1)}},
		{name: "text parameter keeps its text", declared: "string", value: "[1]", want: "[1]"},
		{name: "bytes keep their text", declared: "[]byte", value: "[1]", want: "[1]"},
		{name: "any keeps its text", declared: "any", value: "[1]", want: "[1]"},
		{name: "wrong kind stays", declared: "map", value: "[1]", want: "[1]"},
		{name: "null stays", declared: "[]any", value: "null", want: "null"},
		{name: "a real list stays", declared: "[]any", value: []any{1}, want: []any{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			input, err := workflow.NewFunctionInputWith(map[string]any{"p": tt.value})
			require.NoError(t, err)

			parseTextArguments(map[string]workflow.ParameterSchema{"p": {Name: "p", Type: tt.declared}, "unset": {Name: "unset", Type: "[]any"}}, input)

			assert.Equal(t, tt.want, input.Get("p"))
			assert.Nil(t, input.Get("unset"))
		})
	}
}
