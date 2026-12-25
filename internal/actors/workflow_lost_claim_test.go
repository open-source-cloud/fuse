package actors

import (
	"errors"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// lostClaim answers that another replica runs the workflow.
type lostClaim struct{ repositories.ClaimRepository }

func (lostClaim) ClaimWorkflow(string, string) (bool, error) { return false, nil }

// A message can wait in the mailbox while the claim is lost. The replica that runs the workflow has
// to get it, and this one must not touch the workflow.
func TestWorkflowHandler_LostClaim_PassesOnWhatArrivesBeforeTheInstanceStops(t *testing.T) {
	tests := []struct {
		name  string
		state internalworkflow.State
		msg   func(id workflow.ID) messaging.Message
		want  []signals.Kind
	}{
		{
			name:  "cancel",
			state: internalworkflow.StateRunning,
			msg:   func(id workflow.ID) messaging.Message { return messaging.NewCancelWorkflowMessage(id, "test") },
			want:  []signals.Kind{signals.KindCancel},
		},
		{
			name:  "cancel of an ended workflow",
			state: internalworkflow.StateFinished,
			msg:   func(id workflow.ID) messaging.Message { return messaging.NewCancelWorkflowMessage(id, "test") },
		},
		{
			name:  "result of a child",
			state: internalworkflow.StateSleeping,
			msg: func(id workflow.ID) messaging.Message {
				return messaging.NewSubWorkflowCompletedMessage(id, 1, workflow.NewExecID(1), "child", "finished", nil)
			},
			want: []signals.Kind{signals.KindSubWorkflowCompleted},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			handler, spy := newTerminalHandler(t)
			stored := handler.workflow
			stored.SetState(tt.state)
			require.NoError(t, spy.WorkflowRepository.Save(stored))
			before, err := handler.journalRepo.LoadAll(stored.ID().String())
			require.NoError(t, err)
			store := &storedSignals{}
			handler.workflow, handler.rootSpan = nil, nil
			handler.graphService = noMetadata{}
			handler.claimRepo = lostClaim{}
			handler.signalStore = store
			handler.startSlots = make(chan struct{}, 1)
			require.NoError(t, handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: stored.ID()}}))

			// Act
			err = handler.HandleMessage(gen.PID{}, tt.msg(stored.ID()))

			// Assert
			require.NoError(t, err)
			kinds := make([]signals.Kind, 0, len(store.all))
			for _, sig := range store.all {
				assert.Equal(t, stored.ID(), sig.WorkflowID)
				kinds = append(kinds, sig.Kind)
			}
			assert.ElementsMatch(t, tt.want, kinds)
			assert.Empty(t, spy.state, "the workflow must not be saved here")
			after, err := handler.journalRepo.LoadAll(stored.ID().String())
			require.NoError(t, err)
			assert.Len(t, after, len(before), "nothing must be written to the journal here")
		})
	}
}

type unreadableJournal struct{ repositories.JournalRepository }

func (unreadableJournal) LoadAll(string) ([]internalworkflow.JournalEntry, error) {
	return nil, errors.New("no answer")
}

// The workflow is started again later, and the cancel has to wait for that.
func TestWorkflowHandler_UnreadableJournal_KeepsACancelForTheNextInstance(t *testing.T) {
	// Arrange
	handler, spy := newTerminalHandler(t)
	stored := handler.workflow
	stored.SetState(internalworkflow.StateRunning)
	require.NoError(t, spy.WorkflowRepository.Save(stored))
	store := &storedSignals{}
	handler.workflow, handler.rootSpan = nil, nil
	handler.graphService = noMetadata{}
	handler.claimRepo = repositories.NewMemoryClaimRepository()
	handler.journalRepo = unreadableJournal{handler.journalRepo}
	handler.signalStore = store
	handler.startSlots = make(chan struct{}, 1)
	require.NoError(t, handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: stored.ID()}}))

	// Act
	err := handler.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(stored.ID(), "test"))

	// Assert
	require.NoError(t, err)
	require.Len(t, store.all, 1)
	assert.Equal(t, signals.KindCancel, store.all[0].Kind)
	assert.Empty(t, spy.state, "the workflow must not be saved here")
}
