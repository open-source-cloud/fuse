package actors

import (
	"context"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workertask"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func newMemoryWorkerTasks() *services.WorkerTaskService {
	cfg := &config.Config{WorkerTasks: config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 3, TakeTimeout: time.Hour}}
	running := func(workflow.ID) bool { return false }
	return services.NewWorkerTaskService(cfg, repositories.NewMemoryWorkerTaskRepository(running), nil,
		objectstore.NewMemoryObjectStore(), secrets.NewMemorySecretStore(), runwait.NewHub())
}

// newWorkerBooking is a booking where workers do pay and its refund.
func newWorkerBooking(t *testing.T) *booking {
	t.Helper()
	b := newBooking(t, func(s *internalworkflow.GraphSchema) { s.Nodes[2].Undo.Retry = tries(1) })
	pull := &packages.FunctionMetadata{Transport: transport.Pull}
	require.NoError(t, b.graph.UpdateNodeMetadata("pay", pull))
	require.NoError(t, b.graph.UpdateUndoMetadata("pay", pull))
	return b
}

// leaveForWorkers does what the pool does with a function that workers take.
func (b *booking) leaveForWorkers() messaging.ExecuteFunctionMessage {
	b.t.Helper()
	f := b.last()
	require.False(b.t, f.AgentTool, "a worker may return files")
	require.NoError(b.t, b.workers.Enqueue(context.Background(), b.process, &workertask.Task{
		WorkflowID: b.workflowID, ExecID: f.ExecID, PackageID: "x", FunctionID: f.FunctionID, Retry: f.Retry,
	}, nil))
	b.finish(workflow.NewFunctionResultAsync())
	return f
}

func (b *booking) take() []services.TakenTask {
	b.t.Helper()
	taken, _, err := b.workers.Take(context.Background(), b.process, workertask.TakeRequest{PackageID: "x"}, 0)
	require.NoError(b.t, err)
	return taken
}

func (b *booking) answer(task services.TakenTask, status workflow.FunctionOutputStatus) {
	b.t.Helper()
	b.deliver(messaging.NewWorkerResultMessage(b.workflowID, task.ExecID, task.Retry, workflow.NewFunctionOutput(status, nil)))
}

func TestWorkflowHandler_Undo_StepThatNoWorkerTookNeverRan(t *testing.T) {
	b := newWorkerBooking(t).runUntil("x/pay")
	b.leaveForWorkers()

	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))

	assert.Equal(t, "x/cancel", b.last().FunctionID, "there is no payment to wait for or to refund")
	assert.Empty(t, b.take(), "a worker must not pay now")
	b.finish(workflow.NewFunctionResultSuccess())
	assert.Equal(t, internalworkflow.StateCancelled, b.state())
}

func TestWorkflowHandler_Undo_WaitsForTheWorkerThatHasTheStep(t *testing.T) {
	b := newWorkerBooking(t).runUntil("x/pay")
	b.leaveForWorkers()
	pay := b.take()
	require.Len(t, pay, 1)

	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))
	require.Equal(t, "x/pay", b.last().FunctionID)
	b.restartUndoing()
	require.Empty(t, b.process.functions(), "the worker goes on while the engine restarts")
	b.answer(pay[0], workflow.FunctionSuccess)

	assert.Equal(t, "x/refund", b.last().FunctionID)
}

func TestWorkflowHandler_Undo_WorkerThatNeverAnswersLosesTheStep(t *testing.T) {
	b := newWorkerBooking(t).runUntil("x/pay")
	step := b.leaveForWorkers()
	pay := b.take()
	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))

	b.deliver(messaging.NewTimeoutMessage(step.ExecID.String()))

	assert.Equal(t, "x/cancel", b.last().FunctionID)
	_, err := b.workers.Renew(t.Context(), pay[0].Task, pay[0].Lease, 0)
	require.ErrorIs(t, err, workertask.ErrLeaseLost)
	assert.Equal(t, internalworkflow.UndoUnknown, payUndoStatus(t, b))
}

func TestWorkflowHandler_Undo_ByAWorker(t *testing.T) {
	b := newWorkerBooking(t).runUntil("x/pay")
	b.leaveForWorkers()
	b.answer(b.take()[0], workflow.FunctionSuccess)
	b.finish(broken()) // mail
	require.Equal(t, "x/refund", b.last().FunctionID)
	refund := b.leaveForWorkers()

	first := b.take()
	require.Len(t, first, 1)
	b.answer(first[0], workflow.FunctionError)
	require.NoError(t, b.handler.HandleMessage(gen.PID{}, retryUndoMsg{execID: refund.ExecID}))
	b.leaveForWorkers()
	second := b.take()
	require.Len(t, second, 1, "the second try is another task")
	assert.Equal(t, 1, second[0].Retry)

	b.answer(first[0], workflow.FunctionSuccess)
	require.Equal(t, "x/refund", b.last().FunctionID, "the answer to the first try is late")
	b.answer(second[0], workflow.FunctionSuccess)
	assert.Equal(t, "x/cancel", b.last().FunctionID)
}

func TestWorkflowHandler_Undo_ByAWorkerThatNeverAnswers(t *testing.T) {
	b := newWorkerBooking(t).runUntil("x/pay")
	b.leaveForWorkers()
	b.answer(b.take()[0], workflow.FunctionSuccess)
	b.finish(broken())
	refund := b.leaveForWorkers()

	b.deliver(messaging.NewTimeoutMessage(refund.ExecID.String()))

	assert.Empty(t, b.take(), "that try is over")
	assert.Equal(t, retryUndoMsg{execID: refund.ExecID}, b.process.timers[len(b.process.timers)-1].message)
}
