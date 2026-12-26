package ai

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const queryFunction = "fuse/pkg/sql/query"

// memoryWorkflows is a WorkflowStore in memory.
type memoryWorkflows struct {
	schemas  map[string][]byte
	comments []string
	runs     map[string]*WorkflowRunDetails
	problems []WorkflowProblem
}

func (m *memoryWorkflows) Check(string, []byte) ([]WorkflowProblem, error) { return m.problems, nil }

func (m *memoryWorkflows) Save(id string, schema []byte, comment string) error {
	m.schemas[id], m.comments = schema, append(m.comments, comment)
	return nil
}

func (m *memoryWorkflows) Find(id string) ([]byte, error) { return m.schemas[id], nil }

func (m *memoryWorkflows) List(prefix string) ([]StoredWorkflow, error) {
	var own []StoredWorkflow
	for id := range m.schemas {
		if strings.HasPrefix(id, prefix) {
			own = append(own, StoredWorkflow{ID: id})
		}
	}
	return own, nil
}

func (m *memoryWorkflows) Delete(id string) error {
	delete(m.schemas, id)
	return nil
}

func (m *memoryWorkflows) Runs(id, environment string, _ int) ([]WorkflowRun, error) {
	var runs []WorkflowRun
	for runID, run := range m.runs {
		if run.SchemaID == id && run.Environment == environment {
			runs = append(runs, WorkflowRun{ID: runID, Status: run.Status, Error: run.Error})
		}
	}
	return runs, nil
}

func (m *memoryWorkflows) Run(runID string) (*WorkflowRunDetails, error) { return m.runs[runID], nil }

type workflowTools struct{ slowTools }

func (*workflowTools) BoundTool(id string, _ []string) (ToolDescriptor, error) {
	return ToolDescriptor{
		FunctionID: id, MangledName: MangleToolName(id),
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
	}, nil
}

func (*workflowTools) WorkflowSteps() []ToolDescriptor {
	none := map[string]any{"type": "object", "properties": map[string]any{}}
	loop := map[string]any{"type": "object", "properties": map[string]any{"items": map[string]any{}, "concurrency": map[string]any{}}}
	return []ToolDescriptor{
		{FunctionID: triggerFunction, Parameters: none},
		{FunctionID: "fuse/pkg/logic/if", Parameters: none, OpenInputs: true, Branches: []WorkflowBranch{{Name: "if-true", Value: true}}},
		{FunctionID: system.ForEachFullFunctionID, Parameters: loop},
	}
}

// newWriterLife is an agent that may write workflows, send, and query a database with a bound dsn.
func newWriterLife(replies ...reply) (*agentLife, *memoryWorkflows) {
	l := newAgentLife(replies...)
	store := &memoryWorkflows{schemas: map[string][]byte{}, runs: map[string]*WorkflowRunDetails{}}
	l.tools, l.wfs = &workflowTools{slowTools{countingTools{life: l}}}, store
	l.input["allowedTools"] = []any{sendFunction}
	l.input["workflows"] = map[string]any{"timeout": "5m", "maxRuns": 1}
	l.input["toolBindings"] = []any{map[string]any{"function": queryFunction, "name": "reports", "bind": map[string]any{"dsn": "{{secret:TOKEN}}"}}}
	return l, store
}

const (
	reportNodes = `[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"q","function":"reports"}]`
	reportEdges = `[{"id":"e1","from":"start","to":"q","input":[{"source":"flow","variable":"start.sql","mapTo":"query"}]}]`
)

func workflowJSON(name, nodes, edges string) string {
	return fmt.Sprintf(`{"name":%q,"nodes":%s,"edges":%s}`, name, nodes, edges)
}

// useTools runs an agent that makes these calls, one in each turn, and returns their results.
func useTools(t *testing.T, l *agentLife, calls ...[2]string) []map[string]any {
	t.Helper()
	l.model.replies = nil
	for i, call := range calls {
		l.model.replies = append(l.model.replies, toolCallResponse(fmt.Sprint(i), call[0], call[1]))
	}
	l.model.replies = append(l.model.replies, finalAnswer("done"))
	l.model.calls.Store(0)
	l.store = agents.NewMemoryStore()
	l.execID = workflow.NewExecID(1)
	out := l.finish(t)
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	return out.Data["steps"].([]map[string]any)
}

func result(t *testing.T, step map[string]any) map[string]any {
	t.Helper()
	data, ok := step["result"].(map[string]any)
	require.True(t, ok, step)
	return data
}

func TestWorkflowSave_FillsInWhatTheNodeBound(t *testing.T) {
	l, store := newWriterLife()

	steps := useTools(t, l,
		[2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)},
		[2]string{toolWorkflowRead, `{"name":"report"}`},
		[2]string{toolWorkflowList, `{}`},
	)

	saved := result(t, steps[0])
	require.Equal(t, true, saved["saved"], saved)
	id := saved["workflowId"].(string)
	var schema storedSchema
	require.NoError(t, json.Unmarshal(store.schemas[id], &schema))
	assert.Equal(t, queryFunction, schema.Nodes[1].Function)
	assert.Contains(t, schema.Edges[0].Input, workflowMapping{Source: "schema", Value: "{{secret:TOKEN}}", MapTo: "dsn"})
	assert.Equal(t, "5m0s", schema.Timeout["total"])
	assert.Contains(t, store.comments[0], "wf-1")

	read, err := json.Marshal(result(t, steps[1]))
	require.NoError(t, err)
	assert.Contains(t, string(read), `"function":"reports"`)
	assert.NotContains(t, string(read), "TOKEN", "the model reads what it wrote")
	assert.Len(t, result(t, steps[2])["workflows"], 1)
}

func TestWorkflowSave_Refuses(t *testing.T) {
	sendNodes := `[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"s","function":"` + sendFunction + `"}]`
	send := func(mapping string) string { return `[{"id":"e","from":"start","to":"s","input":[` + mapping + `]}]` }
	for name, tc := range map[string]struct{ args, want string }{
		"a function the agent does not have": {workflowJSON("a", strings.ReplaceAll(sendNodes, sendFunction, "fuse/pkg/ssh/exec"), send("")), "cannot use the function"},
		"the function behind a binding":      {workflowJSON("a", strings.ReplaceAll(sendNodes, sendFunction, queryFunction), send("")), "cannot use the function"},
		"a tool the agent was not given":     {workflowJSON("a", strings.ReplaceAll(sendNodes, sendFunction, readFunction), send("")), "cannot use the function"},
		"a secret":                           {workflowJSON("a", sendNodes, send(`{"source":"schema","value":{"x":["{{secret:KEY}}"]},"mapTo":"to"}`)), "not allowed"},
		"a credential":                       {workflowJSON("a", sendNodes, send(`{"source":"schema","value":"{{credential:a.b}}","mapTo":"to"}`)), "not allowed"},
		"the secret source":                  {workflowJSON("a", sendNodes, send(`{"source":"secret","variable":"KEY","mapTo":"to"}`)), "source must be"},
		"an input the tool does not show":    {workflowJSON("a", sendNodes, send(`{"source":"schema","value":"x","mapTo":"token"}`)), "no input"},
		"a bound input":                      {workflowJSON("a", reportNodes, strings.ReplaceAll(reportEdges, `"mapTo":"query"`, `"mapTo":"dsn"`)), "filled in already"},
		"a circle":                           {workflowJSON("a", sendNodes, `[{"id":"e","from":"start","to":"s"},{"id":"f","from":"s","to":"s"}]`), "circle"},
		"a node without an edge":             {workflowJSON("a", sendNodes, `[]`), "no edge leads"},
		"another trigger":                    {workflowJSON("a", strings.ReplaceAll(sendNodes, triggerFunction, sendFunction), send("")), "is the trigger"},
		"a long description":                 {`{"description":"` + strings.Repeat("a", 1001) + `","name":"a","nodes":` + sendNodes + `,"edges":` + send("") + `}`, "more than 1000"},
		"a name that is a path":              {workflowJSON("../x", sendNodes, send("")), "lower case"},
		"too many at once": {workflowJSON("a", strings.ReplaceAll(sendNodes, sendFunction, system.ForEachFullFunctionID),
			send(`{"source":"schema","value":1000,"mapTo":"concurrency"}`)), "from 1 to 10"},
		"a number of the run at once": {workflowJSON("a", strings.ReplaceAll(sendNodes, sendFunction, system.ForEachFullFunctionID),
			send(`{"source":"flow","variable":"start.n","mapTo":"concurrency"}`)), "from 1 to 10"},
	} {
		t.Run(name, func(t *testing.T) {
			l, store := newWriterLife()
			saved := result(t, useTools(t, l, [2]string{toolWorkflowSave, tc.args})[0])
			assert.Equal(t, false, saved["saved"])
			assert.Contains(t, fmt.Sprint(saved["problems"]), tc.want)
			assert.Empty(t, store.schemas)
		})
	}
}

func TestDecodeWorkflow_OnlyTheFieldsOfTheTool(t *testing.T) {
	for _, field := range []string{"triggerConfig", "onFailure", "chat", "a2a", "timeout", "id"} {
		_, err := decodeWorkflow(map[string]any{"name": "a", field: map[string]any{}})
		assert.ErrorContains(t, err, field)
	}
	_, err := decodeWorkflow(map[string]any{"name": "a", "nodes": []any{map[string]any{"id": "x", "function": "y", "undo": map[string]any{}}}})
	assert.ErrorContains(t, err, "undo")
}

func TestWorkflowSave_ReportsWhatFuseRefuses(t *testing.T) {
	l, store := newWriterLife()
	save := [2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)}
	store.problems = []WorkflowProblem{{Error: true, Path: "edges[0]", Message: "is wrong"}}
	assert.Equal(t, []any{"edges[0]: is wrong"}, result(t, useTools(t, l, save)[0])["problems"])
	assert.Empty(t, store.schemas)

	store.problems[0].Error = false
	saved := result(t, useTools(t, l, save)[0])
	assert.Equal(t, true, saved["saved"])
	assert.Equal(t, []any{"edges[0]: is wrong"}, saved["warnings"])
}

func TestWorkflow_APersonTookOver(t *testing.T) {
	l, store := newWriterLife()
	save := [2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)}
	id := result(t, useTools(t, l, save)[0])["workflowId"].(string)
	written := string(store.schemas[id])

	for name, changed := range map[string]string{
		"a node":      strings.ReplaceAll(written, `"id":"q"`, `"id":"r"`),
		"the timeout": strings.ReplaceAll(written, `5m0s`, `1h0m0s`),
		"a notice":    strings.ReplaceAll(written, `"notify":[]`, `"notify":[{"channel":"email","input":{}}]`),
		"a trigger":   strings.Replace(written, `{`, `{"triggerConfig":{"type":"schedule"},`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, written, changed)
			store.schemas[id] = []byte(changed)
			steps := useTools(t, l, save,
				[2]string{toolWorkflowDelete, `{"name":"report"}`}, [2]string{toolWorkflowRun, `{"name":"report"}`})
			for _, step := range steps {
				assert.Contains(t, step["error"], "a person changed this workflow")
			}
			assert.Equal(t, changed, string(store.schemas[id]))
		})
	}
}

func TestWorkflowSave_AtMost(t *testing.T) {
	l, store := newWriterLife()
	save := func(name string) [2]string {
		return [2]string{toolWorkflowSave, workflowJSON(name, reportNodes, reportEdges)}
	}
	prefix := ownerPrefix("", "", "", "")
	for i := range maxOwnWorkflows - 1 {
		store.schemas[fmt.Sprintf("%sw%d", prefix, i)] = []byte(`{}`)
	}
	steps := useTools(t, l, save("last"), save("one-more"), save("last"))
	assert.Equal(t, true, result(t, steps[0])["saved"])
	assert.Contains(t, steps[1]["error"], "the most you can have")
	assert.Equal(t, true, result(t, steps[2])["saved"], "a new version is not one more")
}

func TestWorkflowRun_StopsUntilTheRunEnds(t *testing.T) {
	l, _ := newWriterLife(
		toolCallResponse("1", toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)),
		toolCallResponse("2", toolWorkflowRun, `{"name":"report","input":{"sql":"SELECT 1"},"schemaId":"other"}`),
		toolCallResponse("3", toolWorkflowRun, `{"name":"report"}`),
		finalAnswer("done"),
	)

	waits := l.waits(t, l.finish(t))

	require.Len(t, waits, 1)
	assert.Equal(t, system.AgentWorkflowFullFunctionID, waits[0].FunctionID)
	assert.NotEmpty(t, waits[0].Reference)
	assert.JSONEq(t, `{"input":{"sql":"SELECT 1"}}`, string(waits[0].Input))
	assert.JSONEq(t, `{"schemaId":"`+ownerPrefix("", "", "", "")+`report"}`, string(waits[0].Bound))

	l.answer(t, waits[0], map[string]any{"runId": "r1", "status": "error", "error": "no access with s3cr3t-token"})
	out := l.finish(t)
	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 3)
	assert.Equal(t, "no access with [redacted]", steps[1]["result"].(map[string]any)["error"])
	assert.Contains(t, steps[2]["error"], "the most you can start", "also counted after the agent stopped")
}

func TestWorkflowRun_ChecksAgain(t *testing.T) {
	l, _ := newWriterLife()
	useTools(t, l, [2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)})

	delete(l.input, "toolBindings")
	step := useTools(t, l, [2]string{toolWorkflowRun, `{"name":"report"}`})[0]

	assert.Contains(t, step["error"], "cannot run anymore")
}

func TestWorkflowRun_SameInputAsAnEarlierRun(t *testing.T) {
	l, store := newWriterLife()
	id := result(t, useTools(t, l, [2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)})[0])["workflowId"].(string)
	store.runs["mine"] = &WorkflowRunDetails{SchemaID: id, Status: "error", HasInput: true, Input: map[string]any{"sql": "SELECT 2"}}
	store.runs["other"] = &WorkflowRunDetails{SchemaID: "payroll", HasInput: true}
	store.runs["production"] = &WorkflowRunDetails{SchemaID: id, Environment: "production", HasInput: true}

	steps := useTools(t, l,
		[2]string{toolWorkflowRun, `{"name":"report","sameInputAs":"other"}`},
		[2]string{toolWorkflowRun, `{"name":"report","sameInputAs":"production"}`},
		[2]string{toolWorkflowResult, `{"runId":"other"}`},
	)
	for _, step := range steps {
		assert.Contains(t, step["error"], "none of your workflows has a run")
	}

	l.model.replies = []reply{toolCallResponse("1", toolWorkflowRun, `{"name":"report","sameInputAs":"mine"}`)}
	l.model.calls.Store(0)
	l.store, l.execID = agents.NewMemoryStore(), workflow.NewExecID(1)
	waits := l.waits(t, l.finish(t))
	assert.JSONEq(t, `{"input":{"sql":"SELECT 2"}}`, string(waits[0].Input))
}

func TestWorkflowRunDetails_AreCutAndWithoutSecrets(t *testing.T) {
	l, store := newWriterLife()
	long := strings.Repeat("a", maxShownText-5) + "s3cr3t-token"
	store.runs["r"] = &WorkflowRunDetails{
		SchemaID: ownerPrefix("", "", "", "") + "report", Status: "error", Error: "s3cr3t-token refused",
		Steps: make([]WorkflowStepRun, maxShownSteps+7),
	}
	store.runs["r"].Steps[0] = WorkflowStepRun{Node: "q", Input: map[string]any{"dsn": "s3cr3t-token", "text": long}, Output: map[string]any{"rows": make([]int, 500)}}

	details := result(t, useTools(t, l, [2]string{toolWorkflowResult, `{"runId":"r"}`})[0])

	assert.Equal(t, "[redacted] refused", details["error"])
	assert.EqualValues(t, 7, details["stepsLeftOut"])
	steps := details["steps"].([]any)
	require.Len(t, steps, maxShownSteps)
	first := steps[0].(map[string]any)
	assert.Equal(t, "[redacted]", first["input"].(map[string]any)["dsn"])
	assert.NotContains(t, fmt.Sprint(first), "s3cr3", "nor a part of it where the text is cut")
	assert.Len(t, first["output"].(map[string]any)["rows"], maxShownItems+1)
}

func TestOwnerPrefix_SeparatesOwners(t *testing.T) {
	prefixes := []string{
		ownerPrefix("a", "s", "", ""), ownerPrefix("b", "s", "", ""), ownerPrefix("a", "t", "", ""), ownerPrefix("a", "s", "ana", ""),
		ownerPrefix("a", "s", "", "ana"), ownerPrefix("a", "s", "bia", ""), ownerPrefix("as", "", "", ""),
	}
	seen := map[string]bool{}
	for _, p := range prefixes {
		assert.False(t, seen[p])
		seen[p] = true
	}
	assert.Equal(t, ownerPrefix("a", "s", "ana", "1"), ownerPrefix("a", "s", "ana", "2"), "a memory lasts across conversations")
}

func TestWorkflows_AreOffWithoutTheInput(t *testing.T) {
	l, _ := newWriterLife()
	delete(l.input, "workflows")
	step := useTools(t, l, [2]string{toolWorkflowSteps, `{}`})[0]
	assert.NotContains(t, step, "result")

	l.input["workflows"], l.wfs = map[string]any{}, nil
	l.model.calls.Store(0)
	l.store = agents.NewMemoryStore()
	out := l.finish(t)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, fmt.Sprint(out.Data), "not available here")
}

func TestParseWorkflowsConfig(t *testing.T) {
	for _, bad := range []any{true, "on", []any{}, map[string]any{"timeout": "0s"}, map[string]any{"timeout": "1000h"}, map[string]any{"timeout": 5},
		map[string]any{"maxRuns": 0}, map[string]any{"maxRuns": 201}, map[string]any{"schedules": true}} {
		input, err := workflow.NewFunctionInputWith(map[string]any{"workflows": bad})
		require.NoError(t, err)
		_, err = parseWorkflowsConfig(input)
		assert.Error(t, err, bad)
	}
}
