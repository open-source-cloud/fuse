package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// slowTools offers a sleep, a wait and a sub-workflow next to the fast tools of countingTools.
type slowTools struct {
	countingTools
}

func slowDescriptor(id, name string, inputs ...string) ToolDescriptor {
	properties := map[string]any{}
	for _, input := range inputs {
		properties[input] = map[string]any{"type": "string"}
	}
	return ToolDescriptor{
		FunctionID: id, MangledName: name, Slow: true, OptIn: true,
		Parameters: map[string]any{"type": "object", "properties": properties},
	}
}

func (s *slowTools) ListTools() []ToolDescriptor {
	return append(s.countingTools.ListTools(),
		slowDescriptor(system.SleepFullFunctionID, "sleep", "duration"),
		slowDescriptor(system.WaitFullFunctionID, "wait", "timeout"))
}

func (s *slowTools) BoundTool(id string, _ []string) (ToolDescriptor, error) {
	d := slowDescriptor(id, "child", "input")
	d.Parameters["properties"].(map[string]any)["input"] = map[string]any{"type": "object"}
	return d, nil
}

func newSlowLife(replies ...reply) *agentLife {
	l := newAgentLife(replies...)
	l.tools = &slowTools{countingTools{life: l}}
	l.input["allowedTools"] = []any{readFunction, sendFunction, system.SleepFullFunctionID, system.WaitFullFunctionID}
	l.input["toolBindings"] = []any{map[string]any{
		"function": system.SubWorkflowFullFunctionID, "name": "invoice", "description": "Issue an invoice",
		"bind": map[string]any{"schemaId": "invoice", "token": "{{secret:TOKEN}}"},
	}}
	return l
}

type fixedRefs struct{}

func (fixedRefs) ResolveRefs(context.Context, string, string) (string, error) {
	return "s3cr3t-token", nil
}

// waits returns the open waits after a process stopped for them.
func (l *agentLife) waits(t *testing.T, out workflow.FunctionOutput) []agents.Wait {
	t.Helper()
	require.Equal(t, workflow.FunctionWaiting, out.Status, out.Data)
	waits, err := l.store.Waits(t.Context(), l.run())
	require.NoError(t, err)
	return waits
}

// answer ends a wait as the engine does.
func (l *agentLife) answer(t *testing.T, w agents.Wait, data map[string]any) {
	t.Helper()
	now := time.Now()
	w.Call.Status, w.Call.FinishedAt = agents.CallSucceeded, &now
	w.Call.Result, _ = json.Marshal(data)
	require.NoError(t, l.store.FinishCall(t.Context(), w.Call))
}

func TestSlowTool_StopsAndGoesOnWithTheOutcome(t *testing.T) {
	l := newSlowLife(toolCallResponse("1", "wait", `{"timeout":"1h","secret":"x"}`), finalAnswer("done"))

	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 1)
	assert.JSONEq(t, `{"timeout":"1h"}`, string(waits[0].Input), "an input the tool does not offer is dropped")
	assert.NotEmpty(t, waits[0].Reference)
	assert.WithinDuration(t, time.Now().Add(time.Hour), *waits[0].WakeAt, time.Minute)

	again := l.waits(t, l.finish(t))
	require.Equal(t, waits[0].ExecID, again[0].ExecID, "starting the agent too early changes nothing")
	require.Equal(t, int32(1), l.model.calls.Load(), "nor does it ask the model")

	l.answer(t, waits[0], map[string]any{"data": map[string]any{"paid": true}})
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "done", out.Data["output"])
	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 1)
	assert.Equal(t, map[string]any{"data": map[string]any{"paid": true}}, steps[0]["result"])
}

func TestSlowTool_LaterCallsOfTheTurnWait(t *testing.T) {
	// "Wait for the payment, then send" is one turn: sending before the event would be wrong.
	l := newSlowLife(
		twoCalls(toolCallPart("1", "wait", `{}`), toolCallPart("2", "test__send", `{"to":"ana"}`)),
		finalAnswer("done"),
	)
	waits := l.waits(t, l.finish(t))
	require.Zero(t, l.sends.Load())

	l.answer(t, waits[0], map[string]any{"data": nil})
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, int32(1), l.sends.Load())
	assert.Len(t, out.Data["steps"], 2)
}

func TestSlowTool_EarlierCallsOfTheTurnRunOnce(t *testing.T) {
	l := newSlowLife(
		twoCalls(toolCallPart("1", "test__send", `{"to":"ana"}`), toolCallPart("2", "wait", `{}`)),
		finalAnswer("done"),
	)
	waits := l.waits(t, l.finish(t))
	require.Equal(t, int32(1), l.sends.Load())
	l.answer(t, waits[0], map[string]any{})

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, int32(1), l.sends.Load())
}

func TestSlowTool_SubWorkflowsRunSideBySide(t *testing.T) {
	l := newSlowLife(
		twoCalls(toolCallPart("1", "invoice", `{"input":{"n":1}}`), toolCallPart("2", "invoice", `{"input":"{\"n\":2}"}`)),
		finalAnswer("done"),
	)

	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 2)
	assert.JSONEq(t, `{"input":{"n":2}}`, string(waits[1].Input), "an object written as text is read as one")
	assert.JSONEq(t, `{"schemaId":"invoice","token":"{{secret:TOKEN}}"}`, string(waits[0].Bound), "credentials are saved as references")

	l.answer(t, waits[1], map[string]any{"status": "finished", "output": "with s3cr3t-token inside"})
	require.Len(t, l.waits(t, l.finish(t)), 1)
	l.answer(t, waits[0], map[string]any{"status": "finished"})
	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	steps, err := json.Marshal(out.Data["steps"])
	require.NoError(t, err)
	assert.Contains(t, string(steps), "[redacted]")
	assert.NotContains(t, string(steps), "s3cr3t")
}

func TestSlowTool_BadArgumentsGoBackToTheModel(t *testing.T) {
	l := newSlowLife(
		toolCallResponse("1", "sleep", `{"duration":"soon"}`),
		toolCallResponse("2", "sleep", `{"duration":"9999h"}`),
		toolCallResponse("3", "sleep", `{"duration":"2h"}`),
		finalAnswer("done"),
	)

	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 1)
	l.answer(t, waits[0], map[string]any{"slept": true})
	out := l.finish(t)

	steps := out.Data["steps"].([]map[string]any)
	require.Len(t, steps, 3)
	assert.Equal(t, errSleepDuration.Error(), steps[0]["error"])
	assert.Equal(t, errSleepDuration.Error(), steps[1]["error"])
	assert.Equal(t, map[string]any{"slept": true}, steps[2]["result"])
}

func TestSlowTool_IterationLimitHoldsAcrossWaits(t *testing.T) {
	l := newSlowLife(
		toolCallResponse("1", "sleep", `{"duration":"1h"}`),
		toolCallResponse("2", "sleep", `{"duration":"1h"}`),
		toolCallResponse("3", "sleep", `{"duration":"1h"}`),
	)
	l.input["maxIterations"] = 2
	for range 2 {
		l.answer(t, l.waits(t, l.finish(t))[0], map[string]any{})
	}

	out := l.finish(t)

	require.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], errMaxIterations.Error())
}

func (s *killingStore) StartWait(ctx context.Context, w agents.Wait) error {
	return s.write(func() error { return s.Store.StartWait(ctx, w) })
}

// TestSlowTool_KilledAtEveryWrite kills the engine at each write of a run that waits.
func TestSlowTool_KilledAtEveryWrite(t *testing.T) {
	script := []reply{
		twoCalls(toolCallPart("1", "wait", `{}`), toolCallPart("1", "test__send", `{"to":"ana"}`)),
		twoCalls(toolCallPart("1", "invoice", `{}`), toolCallPart("2", "invoice", `{}`)),
		finalAnswer("done"),
	}
	// run answers every wait and starts processes until the agent ends.
	run := func(t *testing.T, l *agentLife) workflow.FunctionOutput {
		t.Helper()
		for range 10 {
			out := l.finish(t)
			if out.Status != workflow.FunctionWaiting {
				return out
			}
			for _, w := range l.waits(t, out) {
				l.answer(t, w, map[string]any{"ok": true})
			}
		}
		require.Fail(t, "the agent never ended")
		return workflow.FunctionOutput{}
	}
	const processWrites = 12 // more than any one process of this script does
	killedOnce := 0
	for stage := range 3 {
		for at := int32(1); at <= processWrites; at++ {
			for _, after := range []bool{false, true} {
				l := newSlowLife(script...)
				for range stage { // earlier processes that stopped as they should
					for _, w := range l.waits(t, l.finish(t)) {
						l.answer(t, w, map[string]any{"ok": true})
					}
				}
				store := &killingStore{Store: l.store, at: at, after: after, killed: make(chan struct{})}
				select {
				case <-store.killed:
					killedOnce++
				case <-l.process(t, store):
				}

				out := run(t, l)

				name := fmt.Sprintf("stage %d, write %d, after=%v", stage, at, after)
				require.Equal(t, workflow.FunctionSuccess, out.Status, "%s: %v", name, out.Data)
				require.Equal(t, "done", out.Data["output"], name)
				require.Len(t, out.Data["steps"], 4, name)
				require.LessOrEqual(t, l.sends.Load(), int32(1), name)
				calls, err := l.store.Calls(t.Context(), l.run())
				require.NoError(t, err)
				require.Len(t, calls, 4, name)
			}
		}
	}
	require.Greater(t, killedOnce, 20)
}

func TestToolBindings_Names(t *testing.T) {
	parse := func(names ...string) error {
		entries := make([]any, 0, len(names))
		for _, name := range names {
			entries = append(entries, map[string]any{
				"function": system.SubWorkflowFullFunctionID, "name": name, "bind": map[string]any{"schemaId": "x"},
			})
		}
		input, err := workflow.NewFunctionInputWith(map[string]any{"toolBindings": entries})
		require.NoError(t, err)
		_, err = parseToolBindings(input)
		return err
	}

	require.NoError(t, parse("a", "b"), "one function under two names")
	require.ErrorContains(t, parse("a", "a"), "bound twice")
	require.ErrorContains(t, parse("no spaces"), "name must")
}
