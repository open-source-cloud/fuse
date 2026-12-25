package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// foreachGraph loops over a body of two nodes, work and last, where last is the given function, and
// has one more node, end, after the loop.
func foreachGraph(t *testing.T, last string, input map[string]any) *internalworkflow.Graph {
	t.Helper()
	params := map[string]workflow.ParameterSchema{}
	mappings := make([]internalworkflow.InputMapping, 0, len(input))
	for name, value := range input {
		params[name] = workflow.ParameterSchema{Name: name, Type: "any"}
		mappings = append(mappings, internalworkflow.InputMapping{Source: internalworkflow.SourceSchema, Value: value, MapTo: name})
	}
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID:   "foreach-schema",
		Name: "foreach schema",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "loop", Function: system.ForEachFullFunctionID},
			{ID: "work", Function: "debug/nil"},
			{ID: "last", Function: last},
			{ID: "end", Function: "debug/end"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			{ID: "each", From: "loop", To: "work", Conditional: &internalworkflow.EdgeCondition{Name: "each", Value: "each"}},
			{ID: "body", From: "work", To: "last", Input: mappings},
			{ID: "done", From: "loop", To: "end", Conditional: &internalworkflow.EdgeCondition{Name: "done", Value: "done"}},
		},
	})
	require.NoError(t, err)
	require.NoError(t, graph.UpdateNodeMetadata("loop", &packages.FunctionMetadata{
		Output: packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "_foreach_phase"},
	}))
	require.NoError(t, graph.UpdateNodeMetadata("last", &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{Parameters: params}}))
	return graph
}

// withoutWork makes last the only node of the body.
func withoutWork(t *testing.T, graph *internalworkflow.Graph) *internalworkflow.Graph {
	t.Helper()
	schema := graph.Schema()
	nodes, edges := schema.Nodes, schema.Edges
	each := *edges[0]
	each.To, each.Input = "last", edges[1].Input
	schema.Nodes = []*internalworkflow.NodeSchema{nodes[0], nodes[2], nodes[3]}
	schema.Edges = []*internalworkflow.EdgeSchema{&each, edges[2]}
	short, err := internalworkflow.NewGraph(&schema)
	require.NoError(t, err)
	for _, id := range []string{"loop", "last"} {
		node, err := graph.FindNode(id)
		require.NoError(t, err)
		require.NoError(t, short.UpdateNodeMetadata(id, node.FunctionMetadata()))
	}
	return short
}

type systemNodeCase struct {
	name     string
	function string
	input    map[string]any
	// finish delivers what ends the last node of the iteration that runs.
	finish func(t *testing.T, f *waitFixture, h *WorkflowHandler, p *waitProcess)
}

func systemNodeCases() []systemNodeCase {
	return []systemNodeCase{
		{
			name: "sleep", function: system.SleepFullFunctionID, input: map[string]any{"duration": "1s"},
			finish: func(t *testing.T, _ *waitFixture, h *WorkflowHandler, p *waitProcess) {
				require.NoError(t, h.handleMsgSleepWakeUp(p.timers[len(p.timers)-1].message.(messaging.Message)))
			},
		},
		{
			name: "wait", function: system.WaitFullFunctionID,
			finish: func(t *testing.T, f *waitFixture, h *WorkflowHandler, _ *waitProcess) {
				awakeable := f.onlyPending(t)
				require.NoError(t, f.awakeableRepo.Resolve(awakeable.ID, nil))
				require.NoError(t, h.handleMsgAwakeableResolved(resolvedMessage(awakeable, nil)))
			},
		},
		{
			name: "sub-workflow", function: system.SubWorkflowFullFunctionID, input: map[string]any{"schemaId": "child"},
			finish: func(t *testing.T, f *waitFixture, h *WorkflowHandler, _ *waitProcess) {
				entries := h.workflow.Journal().Entries()
				started := entries[len(entries)-1]
				for i := len(entries) - 1; started.Type != internalworkflow.JournalSubWorkflowStarted; i-- {
					started = entries[i]
				}
				execID := workflow.ExecID(started.ExecID)
				child := workflow.ID(started.Data["childWorkflowId"].(string))
				require.NoError(t, h.handleMsgSubWorkflowCompleted(messaging.NewSubWorkflowCompletedMessage(
					f.workflowID, started.ThreadID, execID, child, internalworkflow.StateFinished.String(), nil)))
			},
		},
		{
			name: "async sub-workflow", function: system.SubWorkflowFullFunctionID, input: map[string]any{"schemaId": "child", "async": true},
			finish: func(*testing.T, *waitFixture, *WorkflowHandler, *waitProcess) {},
		},
	}
}

func TestWorkflowHandler_ForEach_BodyMayEndInASystemNode(t *testing.T) {
	const items = 2
	for _, tt := range systemNodeCases() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fixture := newWaitFixture(t)
			fixture.graph = foreachGraph(t, tt.function, tt.input)
			handler, process := fixture.newHandler(t)
			action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
			require.True(t, ok)
			action.Args = map[string]any{"items": []any{"a", "b"}}

			// Act
			handler.handleWorkflowAction(action)
			for i := range items {
				dispatched := process.functions()
				require.Len(t, dispatched, i+1, "each iteration starts when the one before it ends")
				run := dispatched[i]
				require.NoError(t, handler.handleMsgFunctionResult(messaging.NewFunctionResultMessage(
					fixture.workflowID, run.ThreadID, run.ExecID, workflow.NewFunctionResultSuccess())))
				tt.finish(t, fixture, handler, process)
			}

			// Assert
			dispatched := process.functions()
			require.Len(t, dispatched, items+1, "the loop must end")
			end := dispatched[items]
			assert.Equal(t, "debug/end", end.FunctionID)
			require.NoError(t, handler.handleMsgFunctionResult(messaging.NewFunctionResultMessage(
				fixture.workflowID, end.ThreadID, end.ExecID, workflow.NewFunctionResultSuccess())))
			assert.Equal(t, internalworkflow.StateFinished, handler.workflow.State())
		})
	}
}

func TestWorkflowHandler_ForEach_BodyMayStartWithASystemNode(t *testing.T) {
	const items = 2
	for _, tt := range systemNodeCases() {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fixture := newWaitFixture(t)
			fixture.graph = withoutWork(t, foreachGraph(t, tt.function, tt.input))
			handler, process := fixture.newHandler(t)
			action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
			require.True(t, ok)
			action.Args = map[string]any{"items": []any{"a", "b"}}

			// Act
			handler.handleWorkflowAction(action)
			for range items {
				assert.Empty(t, process.functions(), "the pool cannot run a step of the handler")
				process.startIterations(t, handler)
				tt.finish(t, fixture, handler, process)
			}

			// Assert
			dispatched := process.functions()
			require.Len(t, dispatched, 1, "the loop must end")
			assert.Equal(t, "debug/end", dispatched[0].FunctionID)
			require.NoError(t, handler.handleMsgFunctionResult(messaging.NewFunctionResultMessage(
				fixture.workflowID, dispatched[0].ThreadID, dispatched[0].ExecID, workflow.NewFunctionResultSuccess())))
			assert.Equal(t, internalworkflow.StateFinished, handler.workflow.State())
		})
	}
}

func TestWorkflowHandler_ForEach_StartsNoIterationAfterTheEnd(t *testing.T) {
	fixture := newWaitFixture(t)
	fixture.graph = withoutWork(t, foreachGraph(t, system.SubWorkflowFullFunctionID, map[string]any{"schemaId": "child"}))
	handler, process := fixture.newHandler(t)
	action := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	action.Args = map[string]any{"items": []any{"a", "b"}, "concurrency": 2}
	handler.handleWorkflowAction(action)
	handler.workflow.SetState(internalworkflow.StateCancelled)

	process.startIterations(t, handler)

	assert.Zero(t, countChildTriggers(&process.subwfProcess))
}

func TestWorkflowHandler_ForEach_FirstStepHasItsTimeout(t *testing.T) {
	fixture := newWaitFixture(t)
	graph := foreachGraph(t, "debug/nil", nil)
	node, err := graph.FindNode("work")
	require.NoError(t, err)
	node.Schema().Timeout = &internalworkflow.TimeoutConfig{Execution: internalworkflow.FlexibleDuration(time.Minute)}
	fixture.graph = graph
	handler, process := fixture.newHandler(t)
	action := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	action.Args = map[string]any{"items": []any{"a"}}

	handler.handleWorkflowAction(action)

	require.Len(t, process.timers, 1)
	assert.Equal(t, time.Minute, process.timers[0].after)
}

// startIterations delivers, once, the messages that start an iteration.
func (p *waitProcess) startIterations(t *testing.T, h *WorkflowHandler) {
	t.Helper()
	sent := p.sent
	for i := range sent {
		if msg, ok := sent[i].message.(startIterationMsg); ok {
			p.sent[i].message = nil
			require.NoError(t, h.HandleMessage(gen.PID{}, msg))
		}
	}
}

// functions returns the functions sent to the pool so far.
func (p *waitProcess) functions() []messaging.ExecuteFunctionMessage {
	var all []messaging.ExecuteFunctionMessage
	for _, s := range p.sent {
		if msg, ok := s.message.(messaging.Message); ok && msg.Type == messaging.ExecuteFunction {
			all = append(all, msg.Args.(messaging.ExecuteFunctionMessage))
		}
	}
	return all
}
