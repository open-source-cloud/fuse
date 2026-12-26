package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitWith runs a new workflow up to a wait step with these inputs.
func waitWith(t *testing.T, args map[string]any) (*waitFixture, *WorkflowHandler, *waitProcess) {
	t.Helper()
	fixture := newWaitFixture(t)
	handler, process := fixture.newHandler(t)
	action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	action.Args = args
	handler.handleWorkflowAction(action)
	return fixture, handler, process
}

// resume runs a workflow with one system/resume step, over the waits of another, and returns the step's result.
func (f *waitFixture) resume(t *testing.T, args map[string]any) (*waitFixture, *waitProcess, workflow.FunctionOutput) {
	t.Helper()
	other := newWaitFixture(t)
	other.awakeableRepo = f.awakeableRepo
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "resume-schema", Name: "resume",
		Nodes: []*internalworkflow.NodeSchema{{ID: "resume", Function: system.ResumeFullFunctionID}, {ID: "after", Function: "debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "resume", To: "after"}},
	})
	require.NoError(t, err)
	other.graph = graph
	handler, process := other.newHandler(t)
	action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	action.Args = args
	handler.handleWorkflowAction(action)
	return other, process, process.lastResult(t)
}

func (p *waitProcess) lastResult(t *testing.T) workflow.FunctionOutput {
	t.Helper()
	for i := len(p.sent) - 1; i >= 0; i-- {
		if msg, ok := p.sent[i].message.(messaging.Message); ok && msg.Type == messaging.FunctionResult {
			return msg.Args.(messaging.FunctionResultMessage).Result.Output
		}
	}
	require.Fail(t, "the step has no result")
	return workflow.FunctionOutput{}
}

// answers returns what was sent to the workflows that waited.
func (p *waitProcess) answers() []messaging.Message {
	var all []messaging.Message
	for _, s := range p.sent {
		if msg, ok := s.message.(messaging.Message); ok && msg.Type == messaging.AwakeableResolvedMsg {
			all = append(all, msg)
		}
	}
	return all
}

func TestWorkflowHandler_Resume_GivesTheAnswerToTheWorkflowThatWaits(t *testing.T) {
	// Arrange
	waiting, handler, _ := waitWith(t, map[string]any{"key": "phone:5541", "filter": `data.text != ""`})

	// Act
	_, process, output := waiting.resume(t, map[string]any{"key": "phone:5541", "data": map[string]any{"text": "yes"}})
	answers := process.answers()
	require.Len(t, answers, 1)
	require.NoError(t, handler.HandleMessage(gen.PID{}, answers[0]))

	// Assert
	assert.Equal(t, map[string]any{"resumed": true, "count": 1, "workflowIds": []any{waiting.workflowID.String()}}, output.Data)
	wait, _ := handler.workflow.AggregatedOutputSnapshot()["wait"].(map[string]any)
	assert.Equal(t, map[string]any{"text": "yes"}, wait["data"])
	assert.Equal(t, internalworkflow.StateRunning, handler.workflow.State())
}

func TestWorkflowHandler_Resume_NobodyWaits(t *testing.T) {
	waiting, _, _ := waitWith(t, map[string]any{"key": 7.0, "filter": "data.paid"})
	tests := []struct {
		name string
		args map[string]any
		want workflow.FunctionOutputStatus
	}{
		{"another key", map[string]any{"key": "8", "data": map[string]any{"paid": true}}, workflow.FunctionSuccess},
		{"the filter refuses it", map[string]any{"key": "7", "data": map[string]any{"paid": false}}, workflow.FunctionSuccess},
		{"required", map[string]any{"key": "8", "required": true}, workflow.FunctionError},
		{"no key", map[string]any{}, workflow.FunctionError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, process, output := waiting.resume(t, tt.args)

			assert.Equal(t, tt.want, output.Status)
			assert.Empty(t, process.answers())
			if tt.want == workflow.FunctionSuccess {
				assert.Equal(t, false, output.Data["resumed"])
			}
			waiting.onlyPending(t)
		})
	}
}

func TestWorkflowHandler_Resume_RunsAgainWithoutTakingAnotherWait(t *testing.T) {
	// Arrange: the step answered, and the replica stopped before it stored its result.
	waiting, _, _ := waitWith(t, map[string]any{"key": "order:1"})
	args := map[string]any{"key": "order:1", "data": "first"}
	resuming, _, _ := waiting.resume(t, args)
	asksAgain := waiting.onlyResolved(t)
	next := *asksAgain
	next.ID, next.Status, next.Result = "next-question", internalworkflow.AwakeablePending, nil
	require.NoError(t, waiting.awakeableRepo.Save(&next))

	// Act
	handler, process := resuming.newHandler(t)
	entries, err := resuming.journalRepo.LoadAll(resuming.workflowID.String())
	require.NoError(t, err)
	handler.workflow.Journal().LoadFrom(entries)
	action, ok := handler.workflow.Resume().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	action.Args = args
	handler.handleWorkflowAction(action)

	// Assert
	assert.Equal(t, 1, process.lastResult(t).Data["count"])
	answers := process.answers()
	require.Len(t, answers, 1, "it tells the same workflow again, which ignores it")
	resolved := answers[0].Args.(messaging.AwakeableResolvedMessage)
	assert.Equal(t, asksAgain.ID, resolved.AwakeableID)
	assert.Equal(t, map[string]any{"value": "first"}, resolved.Data)
	assert.Equal(t, internalworkflow.AwakeablePending, waiting.statusOf(t, "next-question"))
}

func (f *waitFixture) onlyResolved(t *testing.T) *internalworkflow.Awakeable {
	t.Helper()
	entries, err := f.journalRepo.LoadAll(f.workflowID.String())
	require.NoError(t, err)
	for _, entry := range entries {
		if entry.Type == internalworkflow.JournalAwakeableCreated {
			awakeable, err := f.awakeableRepo.FindByID(entry.Data["awakeableId"].(string))
			require.NoError(t, err)
			require.Equal(t, internalworkflow.AwakeableResolved, awakeable.Status)
			return awakeable
		}
	}
	require.Fail(t, "no wait")
	return nil
}

func TestWorkflowHandler_Wait_FailsOnInputsItCannotUse(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"filter":  {"filter": "data.order =="},
		"key":     {"key": ""},
		"timeout": {"timeout": "soon"},
	} {
		t.Run(name, func(t *testing.T) {
			fixture, handler, process := waitWith(t, args)

			assert.Equal(t, workflow.FunctionError, process.lastResult(t).Status)
			assert.Equal(t, internalworkflow.StateRunning, handler.workflow.State())
			pending, err := fixture.awakeableRepo.FindPending(fixture.workflowID.String())
			require.NoError(t, err)
			assert.Empty(t, pending)
		})
	}
}

func TestWorkflowHandler_Wait_AFailedWorkflowLeavesNoWait(t *testing.T) {
	fixture, handler, _ := waitWith(t, map[string]any{"key": "order:1"})
	awakeable := fixture.onlyPending(t)

	handler.completeWithError("other", "a parallel step failed")
	require.NoError(t, handler.handleMsgAwakeableResolved(resolvedMessage(awakeable, nil)))

	assert.Equal(t, internalworkflow.AwakeableCancelled, fixture.statusOf(t, awakeable.ID))
	assert.Equal(t, internalworkflow.StateError, handler.workflow.State(), "a late answer does not bring it back")
}

func TestWorkflowHandler_Wait_OfAnInterruptedLoopIsClosed(t *testing.T) {
	// Arrange: an item waits when the replica stops.
	fixture := newWaitFixture(t)
	fixture.graph = foreachGraph(t, system.WaitFullFunctionID, map[string]any{"key": "order:1"})
	handler, process := fixture.newHandler(t)
	handler.workflow.SetTriggerInput(map[string]any{"items": []any{"a"}})
	handler.handleWorkflowAction(handler.workflow.Trigger())
	work := process.functions()[0]
	require.NoError(t, handler.handleMsgFunctionResult(messaging.NewFunctionResultMessage(
		fixture.workflowID, work.ThreadID, work.ExecID, workflow.NewFunctionResultSuccess())))
	old := fixture.onlyPending(t)

	// Act
	resumed, _ := fixture.newHandler(t)
	entries, err := fixture.journalRepo.LoadAll(fixture.workflowID.String())
	require.NoError(t, err)
	resumed.workflow.Journal().LoadFrom(entries)
	resumed.workflow.Resume()
	resumed.closeAbandonedWaits()

	// Assert
	assert.Equal(t, internalworkflow.AwakeableCancelled, fixture.statusOf(t, old.ID), "the item starts again and waits again")
}
