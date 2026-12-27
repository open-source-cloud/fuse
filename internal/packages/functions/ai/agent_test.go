package ai

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// --- test doubles -----------------------------------------------------------

type fakeToolRegistry struct {
	descriptors []ToolDescriptor
	steps       []ToolDescriptor
	bindable    map[string]ToolDescriptor // function id -> descriptor offered when bound
	boundNames  map[string][]string
	invoke      func(string, *workflow.ExecutionInfo) (workflow.FunctionResult, error)
	invoked     []string
	accounts    map[string][]AccountTool // group -> its functions
}

func (f *fakeToolRegistry) ListTools() []ToolDescriptor { return f.descriptors }

func (f *fakeToolRegistry) WorkflowSteps() []ToolDescriptor { return f.steps }

func (f *fakeToolRegistry) AccountTools(group string, bound []string) ([]AccountTool, error) {
	tools, ok := f.accounts[group]
	if !ok {
		return nil, fmt.Errorf("%s has no functions for %v", group, bound)
	}
	return tools, nil
}

func (f *fakeToolRegistry) BoundTool(id string, bound []string) (ToolDescriptor, error) {
	d, ok := f.bindable[id]
	if !ok {
		return ToolDescriptor{}, fmt.Errorf("function cannot be an agent tool: %s", id)
	}
	if f.boundNames == nil {
		f.boundNames = map[string][]string{}
	}
	f.boundNames[id] = bound
	return d, nil
}

func (f *fakeToolRegistry) InvokeTool(id string, e *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	f.invoked = append(f.invoked, id)
	if f.invoke != nil {
		return f.invoke(id, e)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"ok": true}), nil
}

// --- helpers ----------------------------------------------------------------

var sumDescriptor = ToolDescriptor{
	FunctionID:  "fuse/pkg/logic/sum",
	MangledName: "fuse__pkg__logic__sum",
	Description: "sum",
	Parameters:  map[string]any{"type": "object", "properties": map[string]any{"values": map[string]any{"type": "array"}}},
}

var randDescriptor = ToolDescriptor{
	FunctionID:  "fuse/pkg/logic/rand",
	MangledName: "fuse__pkg__logic__rand",
	Description: "rand",
	Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
}

func runAgent(t *testing.T, providers llm.Registry, tools ToolRegistry, input map[string]any) (bool, workflow.FunctionOutput) {
	t.Helper()
	return runAgentWith(t, providers, tools, Options{}, input)
}

func runAgentWith(t *testing.T, providers llm.Registry, tools ToolRegistry, opts Options, input map[string]any) (bool, workflow.FunctionOutput) {
	t.Helper()
	if opts.Agents == nil {
		opts.Agents = agents.NewMemoryStore()
	}
	return runFunction(t, makeAgentFunction(providers, tools, NopUsageRecorder{}, opts), "", input)
}

// --- tests ------------------------------------------------------------------

func TestAgent_HappyPathSingleToolCall(t *testing.T) {
	prov := &fakeModel{
		replies: []reply{
			toolCallResponse("call-1", "fuse__pkg__logic__sum", `{"values":[2,3]}`),
			finalAnswer("the sum is 5"),
		},
	}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(_ string, _ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccessWith(map[string]any{"sum": 5}), nil
		},
	}

	async, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "add 2 and 3"})

	require.True(t, async)
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "the sum is 5", out.Data["output"])

	// the sum tool was actually invoked
	assert.Equal(t, []string{"fuse/pkg/logic/sum"}, tools.invoked)

	// the first request advertised the sum tool
	require.Len(t, prov.requests, 2)
	require.Len(t, prov.requests[0].tools, 1)
	assert.Equal(t, "fuse__pkg__logic__sum", prov.requests[0].tools[0].Name)
	assert.Empty(t, prov.requests[0].mode, "the model decides whether to call a tool")

	// the second request fed the tool result back, threaded by the call id
	result := prov.requests[1].toolResult(t)
	assert.Equal(t, "call-1", result.ID)
	assert.Equal(t, map[string]any{"sum": float64(5)}, result.Response)

	// usage aggregated across both calls
	usage, ok := out.Data["usage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 3, usage["promptTokens"])
	assert.Equal(t, 6, usage["totalTokens"])

	// trace recorded the call
	steps, ok := out.Data["steps"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, steps, 1)
	assert.Equal(t, "fuse/pkg/logic/sum", steps[0]["tool"])
	assert.Equal(t, map[string]any{"sum": 5}, steps[0]["result"])
}

func TestAgent_DirectAnswerNoTools(t *testing.T) {
	prov := &fakeModel{replies: []reply{finalAnswer("hello there")}}
	tools := &fakeToolRegistry{}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "say hello"})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "hello there", out.Data["output"])
	assert.Empty(t, tools.invoked)
	steps, ok := out.Data["steps"].([]map[string]any)
	require.True(t, ok)
	assert.Empty(t, steps)
}

func TestAgent_MissingInputReturnsSyncError(t *testing.T) {
	prov := &fakeModel{}
	async, out := runAgent(t, registryWith(prov), &fakeToolRegistry{}, map[string]any{"input": ""})
	assert.False(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestAgent_UnknownProviderDeliveredAsErrorOutput(t *testing.T) {
	// Provider resolution happens inside the async goroutine (it may hit the secret store for
	// per-context keys), so an unknown provider surfaces as an async FunctionError, not a sync one.
	prov := &fakeModel{}
	async, out := runAgent(t, registryWith(prov), &fakeToolRegistry{}, map[string]any{"input": "hi", "provider": "nope"})
	assert.True(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestAgent_UnknownToolFedBackAndContinues(t *testing.T) {
	prov := &fakeModel{
		replies: []reply{
			toolCallResponse("c1", "bogus__tool", `{}`),
			finalAnswer("recovered"),
		},
	}
	tools := &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor}}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "use a tool"})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "recovered", out.Data["output"])
	assert.Empty(t, tools.invoked, "an unknown tool is never invoked")

	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 1)
	assert.Equal(t, "bogus__tool", steps[0]["tool"])
	assert.Contains(t, steps[0]["error"], "unknown or disallowed tool")

	assert.Contains(t, prov.requests[1].toolResult(t).Response, "error")
}

func TestAgent_MaxIterationsReached(t *testing.T) {
	prov := &fakeModel{
		replies: []reply{toolCallResponse("c1", "fuse__pkg__logic__sum", `{}`)},
		repeat:  true,
	}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(_ string, _ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccessWith(map[string]any{"sum": 0}), nil
		},
	}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "loop forever", "maxIterations": 3})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "max iterations")
	assert.Len(t, prov.requests, 3, "should stop exactly at the iteration limit")
}

func TestAgent_ToolErrorSurfacedAndContinues(t *testing.T) {
	prov := &fakeModel{
		replies: []reply{
			toolCallResponse("c1", "fuse__pkg__logic__sum", `{}`),
			finalAnswer("ok"),
		},
	}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(_ string, _ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResult(workflow.FunctionError, map[string]any{"error": "boom"}), nil
		},
	}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "use tool"})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 1)
	assert.Contains(t, steps[0]["error"], "tool returned an error")
}

func TestAgent_AsyncToolUnsupported(t *testing.T) {
	prov := &fakeModel{
		replies: []reply{
			toolCallResponse("c1", "fuse__pkg__logic__sum", `{}`),
			finalAnswer("done"),
		},
	}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(_ string, _ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultAsync(), nil
		},
	}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{"input": "use async tool"})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 1)
	assert.Contains(t, steps[0]["error"], "asynchronous")
}

func TestAgent_AllowedToolsFilter(t *testing.T) {
	prov := &fakeModel{replies: []reply{finalAnswer("ok")}}
	tools := &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor, randDescriptor}}

	_, out := runAgent(t, registryWith(prov), tools, map[string]any{
		"input":        "do it",
		"allowedTools": []any{"fuse/pkg/logic/sum"},
	})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	require.Len(t, prov.requests, 1)
	require.Len(t, prov.requests[0].tools, 1, "only the allowlisted tool should be offered")
	assert.Equal(t, "fuse__pkg__logic__sum", prov.requests[0].tools[0].Name)
}

func TestAgent_OptInToolsNeedAllowedTools(t *testing.T) {
	restTool := ToolDescriptor{FunctionID: "petstore/listPets", MangledName: MangleToolName("petstore/listPets"), OptIn: true}
	tests := []struct {
		name      string
		allowed   any
		wantTools []string
	}{
		{name: "no allowlist offers built-in tools only", wantTools: []string{"fuse__pkg__logic__sum"}},
		{name: "allowlisted opt-in tool is offered", allowed: []any{"petstore/listPets"}, wantTools: []string{"petstore__listPets"}},
		{name: "allowlist as a string slice", allowed: []string{"petstore/listPets"}, wantTools: []string{"petstore__listPets"}},
		{name: "allowlist as JSON text", allowed: `["petstore/listPets"]`, wantTools: []string{"petstore__listPets"}},
		{name: "allowlist as plain text", allowed: "petstore/listPets", wantTools: []string{"petstore__listPets"}},
		{name: "allowlist without a valid id offers no tool", allowed: []any{42}, wantTools: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := &fakeModel{replies: []reply{finalAnswer("ok")}}
			tools := &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor, restTool}}
			input := map[string]any{"input": "do it"}
			if tt.allowed != nil {
				input["allowedTools"] = tt.allowed
			}

			_, out := runAgent(t, registryWith(prov), tools, input)

			assert.Equal(t, workflow.FunctionSuccess, out.Status)
			require.Len(t, prov.requests, 1)
			assert.Equal(t, tt.wantTools, prov.requests[0].toolNames())
		})
	}
}

func TestAgent_ProviderErrorDeliveredAsErrorOutput(t *testing.T) {
	prov := &fakeModel{replies: []reply{{err: errors.New("upstream boom")}}}
	_, out := runAgent(t, registryWith(prov), &fakeToolRegistry{}, map[string]any{"input": "hi"})
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "boom")
}

func TestClampIterations(t *testing.T) {
	t.Parallel()
	assert.Equal(t, defaultMaxIterations, clampIterations(0))
	assert.Equal(t, defaultMaxIterations, clampIterations(-5))
	assert.Equal(t, 7, clampIterations(7))
	assert.Equal(t, maxMaxIterations, clampIterations(1000))
}

func TestAgentFunctionMetadata_Shape(t *testing.T) {
	t.Parallel()
	meta := AgentFunctionMetadata()
	assert.False(t, meta.Input.CustomParameters)

	names := make(map[string]bool)
	for _, p := range meta.Input.Parameters {
		names[p.Name] = p.Required
	}
	require.Contains(t, names, "input")
	assert.True(t, names["input"], "input is required")
	assert.Contains(t, names, "maxIterations")
	assert.Contains(t, names, "allowedTools")
}
