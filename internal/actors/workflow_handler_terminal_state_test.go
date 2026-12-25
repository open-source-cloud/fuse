package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// terminalSaveSpy records what a client could already read at the moment a terminal state becomes
// visible in the repository.
type terminalSaveSpy struct {
	repositories.WorkflowRepository
	traceRepo   repositories.TraceRepository
	journalRepo repositories.JournalRepository

	state         internalworkflow.State
	traceReadable bool
	journalEnded  bool
}

func (s *terminalSaveSpy) Save(wf *internalworkflow.Workflow) error {
	id := wf.ID().String()
	_, traceErr := s.traceRepo.FindByWorkflowID(id)
	entries, journalErr := s.journalRepo.LoadAll(id)
	s.state = wf.State()
	s.traceReadable = traceErr == nil
	s.journalEnded = journalErr == nil && len(entries) > 0 && entries[len(entries)-1].State == wf.State()
	return s.WorkflowRepository.Save(wf)
}

type terminalProcess struct {
	subwfProcess
}

func (p *terminalProcess) Parent() gen.PID { return gen.PID{} }

func newTerminalHandler(t *testing.T) (*WorkflowHandler, *terminalSaveSpy) {
	t.Helper()
	wf := internalworkflow.New(workflow.NewID(), subwfChildGraph(t), "default")
	traceRepo := repositories.NewMemoryTraceRepository()
	spy := &terminalSaveSpy{WorkflowRepository: repositories.NewMemoryWorkflowRepository(), traceRepo: traceRepo, journalRepo: repositories.NewMemoryJournalRepository()}
	handler, _ := subwfNewHandler(wf, spy, spy.journalRepo)

	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.Process = &terminalProcess{subwfProcess{log: &subwfLog{}}}
	handler.traceRepo = traceRepo
	handler.eventBus = events.NewMemoryBus(t.Context())
	handler.fuseMetrics = metrics.NewFuseMetrics()
	handler.tracingProvider = provider
	handler.executionTimer = NewExecutionTimer()
	handler.startRootSpan()
	return handler, spy
}

func TestWorkflowHandler_TerminalStateIsSavedAfterTraceAndJournal(t *testing.T) {
	tests := []struct {
		name string
		end  func(*WorkflowHandler) error
		want internalworkflow.State
	}{
		{
			name: "error",
			end:  func(h *WorkflowHandler) error { h.completeWithError("", "boom"); return nil },
			want: internalworkflow.StateError,
		},
		{
			name: "cancelled",
			end: func(h *WorkflowHandler) error {
				return h.handleMsgCancelWorkflow(messaging.NewCancelWorkflowMessage(h.workflow.ID(), "test"))
			},
			want: internalworkflow.StateCancelled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, spy := newTerminalHandler(t)

			// Act
			err := tt.end(handler)

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.want, spy.state, "the terminal state must be saved")
			assert.True(t, spy.traceReadable, "the trace must be readable once the state is terminal")
			assert.True(t, spy.journalEnded, "the journal, which the trace and the snapshot are built from, must have the end")
			trace, traceErr := handler.traceRepo.FindByWorkflowID(handler.workflow.ID().String())
			require.NoError(t, traceErr)
			assert.Equal(t, tt.want, trace.Status)
		})
	}
}

type noMetadata struct{ services.GraphService }

func (noMetadata) EnsureNodeMetadata(*internalworkflow.Graph) error { return nil }

// A node can stop between the last lines of the journal and the final state of the workflow. No step
// is left to run then, so whoever takes the workflow over has to end it.
func TestWorkflowHandler_Start_EndsAWorkflowCutOffAtItsEnd(t *testing.T) {
	success := workflow.NewFunctionResultSuccess()
	failure := workflow.FunctionResult{Output: workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": "no stock"})}
	tests := []struct {
		name string
		run  func(wf *internalworkflow.Workflow)
		want internalworkflow.State
	}{
		{name: "after the last step", want: internalworkflow.StateFinished, run: func(wf *internalworkflow.Workflow) {
			runBothSteps(t, wf, success)
		}},
		{name: "after the end", want: internalworkflow.StateFinished, run: func(wf *internalworkflow.Workflow) {
			runBothSteps(t, wf, success)
			wf.SetState(internalworkflow.StateFinished)
		}},
		{name: "after a failure", want: internalworkflow.StateError, run: func(wf *internalworkflow.Workflow) {
			first, ok := wf.Trigger().(*workflowactions.RunFunctionAction)
			require.True(t, ok)
			wf.SetState(internalworkflow.StateRunning)
			wf.SetResultFor(first.FunctionExecID, &failure)
			wf.SetState(internalworkflow.StateError)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, spy := newTerminalHandler(t)
			lost := handler.workflow
			tt.run(lost)
			require.NoError(t, handler.journalRepo.Append(lost.ID().String(), lost.Journal().Entries()...))
			stored := internalworkflow.New(lost.ID(), lost.Graph(), "default")
			stored.SetState(internalworkflow.StateRunning)
			require.NoError(t, spy.WorkflowRepository.Save(stored))
			handler.workflow = nil
			handler.graphService = noMetadata{}
			handler.claimRepo = repositories.NewMemoryClaimRepository()
			handler.startSlots = make(chan struct{}, 1)

			// Act
			handler.start(startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: lost.ID()}})

			// Assert
			assert.Equal(t, tt.want, spy.state)
			trace, err := handler.traceRepo.FindByWorkflowID(lost.ID().String())
			require.NoError(t, err)
			assert.Equal(t, tt.want, trace.Status)
			if tt.want == internalworkflow.StateError {
				assert.Equal(t, "no stock", handler.failReason)
			}
		})
	}
}

func runBothSteps(t *testing.T, wf *internalworkflow.Workflow, result workflow.FunctionResult) {
	t.Helper()
	action := wf.Trigger()
	wf.SetState(internalworkflow.StateRunning)
	for range 2 {
		run, ok := action.(*workflowactions.RunFunctionAction)
		require.True(t, ok)
		wf.SetResultFor(run.FunctionExecID, &result)
		action = wf.Next(run.ThreadID)
	}
	require.Equal(t, workflowactions.ActionNoop, action.Type())
}

func TestWorkflowHandler_Start_EndsAWorkflowCancelledBeforeItStarted(t *testing.T) {
	// Arrange
	handler, spy := newTerminalHandler(t)
	accepted := handler.workflow
	accepted.Accept(map[string]any{"n": 1})
	require.NoError(t, spy.WorkflowRepository.Save(accepted))
	handler.workflow = nil
	handler.graphService = noMetadata{}
	handler.claimRepo = repositories.NewMemoryClaimRepository()
	handler.startSlots = make(chan struct{}, 1)

	// Act
	handler.start(startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: accepted.ID(), cancel: true}})

	// Assert
	assert.Equal(t, internalworkflow.StateCancelled, spy.state)
	trace, err := handler.traceRepo.FindByWorkflowID(accepted.ID().String())
	require.NoError(t, err)
	assert.Equal(t, internalworkflow.StateCancelled, trace.Status)
	assert.Empty(t, trace.Steps)
	assert.False(t, trace.TriggeredAt.IsZero())
}
