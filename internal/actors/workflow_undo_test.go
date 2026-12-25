package actors

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// lineLog keeps the lines of the log.
type lineLog struct {
	subwfLog
	lines []string
}

func (l *lineLog) Info(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *lineLog) Warning(format string, args ...any) { l.Info(format, args...) }
func (l *lineLog) Error(format string, args ...any)   { l.Info(format, args...) }

type loggedProcess struct {
	waitProcess
	lines *lineLog
}

func (p *loggedProcess) Log() gen.Log { return p.lines }

// booking runs start, book, pay and mail one after the other. Undoing book calls x/cancel and undoing
// pay calls x/refund.
type booking struct {
	*waitFixture
	t       *testing.T
	handler *WorkflowHandler
	process *loggedProcess
	notices *notifierSpy
	workers *services.WorkerTaskService
}

func tries(again int) *internalworkflow.RetryPolicy {
	return &internalworkflow.RetryPolicy{MaxAttempts: again, Backoff: internalworkflow.BackoffConfig{Type: "fixed"}}
}

func newBooking(t *testing.T, change func(*internalworkflow.GraphSchema)) *booking {
	t.Helper()
	undo := func(function string) *internalworkflow.UndoConfig {
		return &internalworkflow.UndoConfig{Function: function, Retry: tries(0)}
	}
	schema := &internalworkflow.GraphSchema{
		ID: "booking", Name: "Booking",
		Nodes: []*internalworkflow.NodeSchema{
			{ID: "start", Function: "x/start"},
			{ID: "book", Function: "x/book", Undo: undo("x/cancel")},
			{ID: "pay", Function: "x/pay", Undo: undo("x/refund")},
			{ID: "mail", Function: "x/mail"},
		},
		Edges: []*internalworkflow.EdgeSchema{
			{ID: "e1", From: "start", To: "book"}, {ID: "e2", From: "book", To: "pay"}, {ID: "e3", From: "pay", To: "mail"},
		},
	}
	if change != nil {
		change(schema)
	}
	graph, err := internalworkflow.NewGraph(schema)
	require.NoError(t, err)
	b := &booking{waitFixture: newWaitFixture(t), t: t, notices: &notifierSpy{}, workers: newMemoryWorkerTasks()}
	b.graph = graph
	b.newProcess()
	return b
}

// newProcess starts a handler that knows only what is stored.
func (b *booking) newProcess() {
	handler, process := b.newHandler(b.t)
	b.handler, b.process = handler, &loggedProcess{waitProcess: *process, lines: &lineLog{}}
	handler.Process = b.process
	handler.failureNotifier = b.notices
	handler.workerTasks = b.workers
}

func (b *booking) restartUndoing() {
	b.t.Helper()
	b.newProcess()
	entries, err := b.journalRepo.LoadAll(b.workflowID.String())
	require.NoError(b.t, err)
	b.handler.workflow.Journal().LoadFrom(entries)
	require.True(b.t, b.handler.workflow.ResumeUndo())
	b.handler.resumeUndo()
}

func (b *booking) deliver(msg messaging.Message) {
	b.t.Helper()
	require.NoError(b.t, b.handler.HandleMessage(gen.PID{}, msg))
}

// last returns the function sent last to the pool.
func (b *booking) last() messaging.ExecuteFunctionMessage {
	b.t.Helper()
	sent := b.process.functions()
	require.NotEmpty(b.t, sent)
	return sent[len(sent)-1]
}

func (b *booking) functionIDs() []string {
	sent := b.process.functions()
	ids := make([]string, 0, len(sent))
	for _, f := range sent {
		ids = append(ids, f.FunctionID)
	}
	return ids
}

func (b *booking) finish(result workflow.FunctionResult) {
	b.t.Helper()
	f := b.last()
	b.deliver(messaging.NewFunctionResultMessage(b.workflowID, f.ThreadID, f.ExecID, result))
}

// runUntil runs the workflow until the function is with the pool.
func (b *booking) runUntil(function string) *booking {
	b.t.Helper()
	b.handler.handleWorkflowAction(b.handler.workflow.Trigger())
	b.handler.workflow.SetState(internalworkflow.StateRunning)
	for b.last().FunctionID != function {
		b.finish(workflow.NewFunctionResultSuccess())
	}
	return b
}

func broken() workflow.FunctionResult {
	result, _ := workflow.NewFunctionResultError(errors.New("secret detail"))
	return result
}

func (b *booking) state() internalworkflow.State { return b.handler.workflow.State() }

func TestWorkflowHandler_Undo_BeforeTheFinalStateAndTheNotice(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")

	b.finish(broken())
	assert.Equal(t, "x/refund", b.last().FunctionID)
	assert.Equal(t, internalworkflow.StateRunning, b.state())
	assert.Empty(t, b.notices.recorded, "the notice comes when all is known")
	b.finish(workflow.NewFunctionResultSuccess())
	assert.Equal(t, "x/cancel", b.last().FunctionID)
	b.finish(workflow.NewFunctionResultSuccess())

	assert.Equal(t, internalworkflow.StateError, b.state())
	require.Len(t, b.notices.recorded, 1)
	assert.Equal(t, "mail", b.notices.recorded[0].nodeID)
	assert.Equal(t, "secret detail", b.notices.recorded[0].reason)
	trace, err := b.handler.traceRepo.FindByWorkflowID(b.workflowID.String())
	require.NoError(t, err)
	assert.Equal(t, internalworkflow.UndoDone, trace.Steps[1].Undo.Status)
	log := strings.Join(b.process.lines.lines, "\n")
	assert.Contains(t, log, "undoing step pay")
	assert.Contains(t, log, "step book of workflow "+b.workflowID.String()+" undone")
	assert.NotContains(t, log, "secret detail")
}

func TestWorkflowHandler_Undo_Cancel(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")

	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))
	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "again"))
	b.finish(workflow.NewFunctionResultSuccess())
	assert.Equal(t, internalworkflow.StateRunning, b.state())
	b.finish(workflow.NewFunctionResultSuccess())

	assert.Equal(t, []string{"x/start", "x/book", "x/pay", "x/mail", "x/refund", "x/cancel"}, b.functionIDs())
	assert.Equal(t, internalworkflow.StateCancelled, b.state())
	assert.Empty(t, b.notices.recorded)
}

func TestWorkflowHandler_Undo_CancelWithoutIt(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")

	b.deliver(messaging.NewCancelWithoutUndoMessage(b.workflowID, "test"))

	assert.Equal(t, "x/mail", b.last().FunctionID)
	assert.Equal(t, internalworkflow.StateCancelled, b.state())
}

func TestWorkflowHandler_Undo_CancelStopsIt(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")
	b.finish(broken())

	b.deliver(messaging.NewCancelWithoutUndoMessage(b.workflowID, "leave it"))

	assert.Equal(t, "x/refund", b.last().FunctionID, "book is not undone")
	assert.Equal(t, internalworkflow.StateError, b.state())
	assert.Contains(t, b.notices.recorded[0].reason, "not undone, because the undoing was stopped: pay, book")
}

func TestWorkflowHandler_Undo_TotalTimeout(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")

	require.NoError(t, b.handler.handleMsgWorkflowTimeout())
	b.finish(workflow.NewFunctionResultSuccess())
	b.finish(workflow.NewFunctionResultSuccess())

	assert.Equal(t, internalworkflow.StateError, b.state())
	assert.Contains(t, b.notices.recorded[0].reason, "timeout")
}

func TestWorkflowHandler_Undo_WaitsForTheStepThatRuns(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/pay")
	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))
	require.Equal(t, "x/pay", b.last().FunctionID, "nothing is undone yet")
	assert.Equal(t, internalworkflow.StateRunning, b.state())

	b.finish(workflow.NewFunctionResultSuccess())

	assert.Equal(t, "x/refund", b.last().FunctionID)
}

func TestWorkflowHandler_Undo_StepThatNeverEndsIsLeftAlone(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/pay")
	pay := b.last()
	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))
	timer := b.process.timers[len(b.process.timers)-1]
	assert.Equal(t, undoWaitLimit, timer.after)

	b.deliver(messaging.NewTimeoutMessage(pay.ExecID.String()))

	assert.Equal(t, "x/cancel", b.last().FunctionID)
	assert.Equal(t, internalworkflow.UndoUnknown, payUndoStatus(t, b))
}

// payUndoStatus ends the undoing and returns what became of pay.
func payUndoStatus(t *testing.T, b *booking) internalworkflow.UndoStatus {
	t.Helper()
	b.finish(workflow.NewFunctionResultSuccess())
	trace, err := b.handler.traceRepo.FindByWorkflowID(b.workflowID.String())
	require.NoError(t, err)
	return trace.Steps[2].Undo.Status
}

func TestWorkflowHandler_Undo_TriesAgain(t *testing.T) {
	b := newBooking(t, func(s *internalworkflow.GraphSchema) {
		s.Nodes[2].Undo.Retry = tries(1)
	}).runUntil("x/mail")
	b.finish(broken())
	first := b.last()

	b.finish(broken())
	retry := b.process.timers[len(b.process.timers)-1].message
	require.Equal(t, retryUndoMsg{execID: first.ExecID}, retry)
	require.NoError(t, b.handler.HandleMessage(gen.PID{}, retry))

	assert.Equal(t, first.ExecID, b.last().ExecID)
	assert.Equal(t, "x/refund", b.last().FunctionID)
	b.finish(broken())
	assert.Equal(t, "x/cancel", b.last().FunctionID, "the other steps are undone all the same")
}

func TestWorkflowHandler_Undo_GoesOnAfterARestart(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")
	b.finish(broken())
	b.finish(workflow.NewFunctionResultSuccess())
	inFlight := b.last()
	require.Equal(t, "x/cancel", inFlight.FunctionID)

	b.restartUndoing()

	assert.Equal(t, []string{"x/cancel"}, b.functionIDs(), "pay is not refunded twice")
	assert.Equal(t, inFlight.ExecID, b.last().ExecID, "so the function can tell it is the same undo")
	b.finish(workflow.NewFunctionResultSuccess())
	assert.Equal(t, internalworkflow.StateError, b.state())
	require.Len(t, b.notices.recorded, 1)
	assert.Equal(t, "mail", b.notices.recorded[0].nodeID)
}

func TestWorkflowHandler_Undo_RestartWaitsForAnswerFromOutside(t *testing.T) {
	b := newBooking(t, nil).runUntil("x/mail")
	b.finish(broken())
	refund := b.last()
	b.finish(workflow.NewFunctionResultAsync())
	assert.Equal(t, refund.ExecID, b.last().ExecID)

	b.restartUndoing()
	assert.Empty(t, b.process.functions(), "someone is working on it")
	b.deliver(messaging.NewAsyncFunctionResultMessage(b.workflowID, refund.ExecID, workflow.NewFunctionOutput(workflow.FunctionSuccess, nil)))

	assert.Equal(t, []string{"x/cancel"}, b.functionIDs())
}

func withChildUndo(s *internalworkflow.GraphSchema) {
	s.Nodes[2].Undo = &internalworkflow.UndoConfig{
		Function: system.SubWorkflowFullFunctionID,
		Input:    []internalworkflow.InputMapping{{Source: internalworkflow.SourceSchema, MapTo: "schemaId", Value: "refund"}},
	}
}

func (b *booking) children() []workflow.ID {
	var ids []workflow.ID
	for _, e := range b.handler.workflow.Journal().Entries() {
		if e.Type == internalworkflow.JournalSubWorkflowStarted {
			ids = append(ids, workflow.ID(e.Data["childWorkflowId"].(string)))
		}
	}
	return ids
}

func TestWorkflowHandler_Undo_WithASubWorkflow(t *testing.T) {
	b := newBooking(t, withChildUndo).runUntil("x/mail")

	b.finish(broken())
	children := b.children()
	require.Len(t, children, 1)
	assert.Equal(t, internalworkflow.StateRunning, b.state())

	b.restartUndoing()
	require.Equal(t, children, b.children(), "a restart does not start another one")
	undoExec := undoExecID(t, b)
	b.deliver(messaging.NewSubWorkflowCompletedMessage(b.workflowID, undoExec.Thread(), undoExec, children[0], "finished", nil))

	assert.Equal(t, "x/cancel", b.last().FunctionID)
}

func TestWorkflowHandler_Undo_WithAClosedSubWorkflowFailsAndGoesOn(t *testing.T) {
	for name, closeIt := range closeSchema {
		t.Run(name, func(t *testing.T) {
			b := newBooking(t, func(s *internalworkflow.GraphSchema) {
				withChildUndo(s)
				s.Nodes[2].Undo.Retry = tries(0)
			})
			require.NoError(t, b.graph.UpdateUndoMetadata("pay", &packages.FunctionMetadata{Input: packages.FunctionInputMetadata{
				Parameters: map[string]workflow.ParameterSchema{"schemaId": {Name: "schemaId", Type: "string"}},
			}}))
			b.runUntil("x/mail")
			graphs := newAnyGraphs()
			closeIt(graphs, "refund")
			b.handler.graphService = graphs

			b.finish(broken())
			refused, ok := b.process.sent[len(b.process.sent)-1].message.(messaging.Message)
			require.True(t, ok)
			b.deliver(refused)

			assert.Empty(t, b.children())
			require.Equal(t, "x/cancel", b.last().FunctionID)
			b.finish(workflow.NewFunctionResultSuccess())
			assert.Equal(t, internalworkflow.StateError, b.state())
		})
	}
}

func undoExecID(t *testing.T, b *booking) workflow.ExecID {
	t.Helper()
	for _, e := range b.handler.workflow.Journal().Entries() {
		if e.Type == internalworkflow.JournalUndoStarted {
			return workflow.ExecID(e.ExecID)
		}
	}
	require.Fail(t, "nothing is being undone")
	return ""
}

func TestWorkflowHandler_Undo_RunningChildIsCancelledFirst(t *testing.T) {
	b := newBooking(t, func(s *internalworkflow.GraphSchema) {
		s.Nodes[2].Function = system.SubWorkflowFullFunctionID
		s.Edges[1].Input = []internalworkflow.InputMapping{{Source: internalworkflow.SourceSchema, MapTo: "schemaId", Value: "payment"}}
	}).runUntil("x/book")
	b.finish(workflow.NewFunctionResultSuccess())
	children := b.children()
	require.Len(t, children, 1)

	b.deliver(messaging.NewCancelWorkflowMessage(b.workflowID, "test"))
	assert.Contains(t, b.process.sent, subwfSent{to: gen.Atom("workflow_sup"), message: messaging.NewCancelWorkflowMessage(children[0], "parent cancelled")})
	require.Equal(t, "x/book", b.last().FunctionID, "the child undoes its own steps before book is undone")
	entries := b.handler.workflow.Journal().Entries()
	var step workflow.ExecID
	for _, e := range entries {
		if e.Type == internalworkflow.JournalSubWorkflowStarted {
			step = workflow.ExecID(e.ExecID)
		}
	}
	b.deliver(messaging.NewSubWorkflowCompletedMessage(b.workflowID, step.Thread(), step, children[0], "cancelled", nil))

	assert.Equal(t, "x/cancel", b.last().FunctionID)
	b.finish(workflow.NewFunctionResultSuccess())
	assert.Equal(t, internalworkflow.StateCancelled, b.state())
}

func TestWorkflowHandler_Undo_WorkflowWithoutItEndsAtOnce(t *testing.T) {
	b := newBooking(t, func(s *internalworkflow.GraphSchema) { s.Nodes[1].Undo, s.Nodes[2].Undo = nil, nil }).runUntil("x/mail")

	b.finish(broken())

	assert.Equal(t, internalworkflow.StateError, b.state())
	entries, err := b.journalRepo.LoadAll(b.workflowID.String())
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(string(e.Type), "undo:"), e.Type)
	}
}
