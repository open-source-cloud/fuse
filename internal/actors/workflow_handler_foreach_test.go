package actors

import (
	"testing"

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

func TestWorkflowHandler_ForEach_BodyMayEndInASystemNode(t *testing.T) {
	const items = 2
	tests := []struct {
		name     string
		function string
		input    map[string]any
		// finish delivers what ends the last node of the iteration on the given thread.
		finish func(t *testing.T, f *waitFixture, h *WorkflowHandler, p *waitProcess)
	}{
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
	for _, tt := range tests {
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
