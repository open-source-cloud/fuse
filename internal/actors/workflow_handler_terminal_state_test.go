package actors

import (
	"testing"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/metrics"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/tracing"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// terminalSaveSpy records what a client could already read at the moment a terminal state becomes
// visible in the repository.
type terminalSaveSpy struct {
	repositories.WorkflowRepository
	traceRepo repositories.TraceRepository

	state          internalworkflow.State
	traceReadable  bool
	snapshotStored bool
}

func (s *terminalSaveSpy) Save(wf *internalworkflow.Workflow) error {
	id := wf.ID().String()
	_, traceErr := s.traceRepo.FindByWorkflowID(id)
	ref, refErr := s.GetSnapshotRef(id)
	s.state = wf.State()
	s.traceReadable = traceErr == nil
	s.snapshotStored = refErr == nil && ref != ""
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
	spy := &terminalSaveSpy{WorkflowRepository: repositories.NewMemoryWorkflowRepository(), traceRepo: traceRepo}
	handler, _ := subwfNewHandler(wf, spy, repositories.NewMemoryJournalRepository())

	provider, err := tracing.NewProvider(&config.Config{})
	require.NoError(t, err)
	handler.Process = &terminalProcess{subwfProcess{log: &subwfLog{}}}
	handler.traceRepo = traceRepo
	handler.objectStore = objectstore.NewMemoryObjectStore()
	handler.eventBus = events.NewMemoryBus(t.Context())
	handler.fuseMetrics = metrics.NewFuseMetrics()
	handler.tracingProvider = provider
	handler.executionTimer = NewExecutionTimer()
	handler.startRootSpan()
	return handler, spy
}

func TestWorkflowHandler_TerminalStateIsSavedAfterTraceAndSnapshot(t *testing.T) {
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
			assert.True(t, spy.snapshotStored, "the snapshot must be stored once the state is terminal")
			trace, traceErr := handler.traceRepo.FindByWorkflowID(handler.workflow.ID().String())
			require.NoError(t, traceErr)
			assert.Equal(t, tt.want, trace.Status)
		})
	}
}
