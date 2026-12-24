package actors

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// recordedFailure is what the handler told the notifier, and the state clients could read then.
type recordedFailure struct {
	nodeID, reason string
	savedState     internalworkflow.State
}

type notifierSpy struct {
	repo      repositories.WorkflowRepository
	recorded  []recordedFailure
	delivered int
}

func (s *notifierSpy) Record(wf *internalworkflow.Workflow, nodeID, reason string) (bool, error) {
	r := recordedFailure{nodeID: nodeID, reason: reason}
	if spy, ok := s.repo.(*terminalSaveSpy); ok {
		r.savedState = spy.state
	}
	s.recorded = append(s.recorded, r)
	return len(s.recorded) == 1 && wf != nil, nil // a workflow gets its notices once
}

func (s *notifierSpy) Deliver(workflow.ID) { s.delivered++ }

// startFailing triggers a workflow of one node with the given retry policy.
func startFailing(t *testing.T, retry *internalworkflow.RetryPolicy) (*WorkflowHandler, *notifierSpy, workflow.ExecID) {
	t.Helper()
	handler, saves := newTerminalHandler(t)
	graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
		ID: "failing", Name: "Failing",
		Nodes: []*internalworkflow.NodeSchema{{ID: "pay", Function: "debug/fail", Retry: retry}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "pay", To: "end"}},
	})
	require.NoError(t, err)
	handler.workflow = internalworkflow.New(workflow.NewID(), graph, "default")
	spy := &notifierSpy{repo: saves}
	handler.failureNotifier = spy
	action, ok := handler.workflow.Trigger().(*workflowactions.RunFunctionAction)
	require.True(t, ok)
	handler.workflow.SetState(internalworkflow.StateRunning)
	return handler, spy, action.FunctionExecID
}

func fail(t *testing.T, h *WorkflowHandler, execID workflow.ExecID) {
	t.Helper()
	result, _ := workflow.NewFunctionResultError(errors.New("card refused"))
	require.NoError(t, h.handleMsgFunctionResult(messaging.NewFunctionResultMessage(h.workflow.ID(), 0, execID, result)))
}

func TestWorkflowHandler_Failure_IsRecordedBeforeTheFinalState(t *testing.T) {
	h, spy, execID := startFailing(t, nil)

	fail(t, h, execID)

	require.Len(t, spy.recorded, 1)
	assert.Equal(t, "pay", spy.recorded[0].nodeID)
	assert.Equal(t, "card refused", spy.recorded[0].reason)
	assert.NotEqual(t, internalworkflow.StateError, spy.recorded[0].savedState)
	assert.Equal(t, 1, spy.delivered)
}

func TestWorkflowHandler_Failure_ManualRetryThatFailsDeliversNothingNew(t *testing.T) {
	h, spy, execID := startFailing(t, nil)
	fail(t, h, execID)

	h.completeWithStepError(execID)

	assert.Len(t, spy.recorded, 2)
	assert.Equal(t, 1, spy.delivered)
}

func TestWorkflowHandler_Failure_NoNoticeWhileRetrying(t *testing.T) {
	h, spy, execID := startFailing(t, &internalworkflow.RetryPolicy{
		MaxAttempts: 1, Backoff: internalworkflow.BackoffConfig{Type: "fixed", InitialInterval: internalworkflow.FlexibleDuration(1)},
	})
	action := func() workflowactions.Action {
		result, _ := workflow.NewFunctionResultError(errors.New("card refused"))
		h.workflow.SetResultFor(execID, &result)
		return h.workflow.HandleNodeFailure(0, execID)
	}

	require.IsType(t, &workflowactions.RetryFunctionAction{}, action(), "the first failure is tried again")
	assert.Empty(t, spy.recorded)

	fail(t, h, execID)
	assert.Len(t, spy.recorded, 1)
}

func TestWorkflowHandler_CancelledWorkflowSendsNoNotice(t *testing.T) {
	h, spy, _ := startFailing(t, nil)

	require.NoError(t, h.handleMsgCancelWorkflow(messaging.NewCancelWorkflowMessage(h.workflow.ID(), "test")))

	assert.Empty(t, spy.recorded)
	assert.Zero(t, spy.delivered)
}

func TestWorkflowHandler_TimeoutSaysSo(t *testing.T) {
	h, spy, _ := startFailing(t, nil)

	require.NoError(t, h.handleMsgWorkflowTimeout())

	require.Len(t, spy.recorded, 1)
	assert.Empty(t, spy.recorded[0].nodeID)
	assert.Contains(t, spy.recorded[0].reason, "timeout")
}
