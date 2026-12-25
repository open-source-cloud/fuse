package actors

import (
	"errors"
	"fmt"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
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

type journalWithoutPayloads struct{ repositories.JournalRepository }

func (journalWithoutPayloads) LoadAll(string) ([]internalworkflow.JournalEntry, error) {
	return nil, fmt.Errorf("fetch input seq=1: %w", objectstore.ErrObjectNotFound)
}

func TestWorkflowHandler_HistoryGoneFromTheBucket(t *testing.T) {
	setup := func(t *testing.T) (*WorkflowHandler, *terminalSaveSpy, workflow.ID) {
		handler, spy := newTerminalHandler(t)
		stored := handler.workflow
		stored.SetState(internalworkflow.StateRunning)
		require.NoError(t, spy.WorkflowRepository.Save(stored))
		require.NoError(t, handler.journalRepo.Append(stored.ID().String(), stored.Journal().NewEntries()...))
		handler.workflow, handler.rootSpan = nil, nil
		handler.graphService = noMetadata{}
		handler.claimRepo = repositories.NewMemoryClaimRepository()
		handler.journalRepo = journalWithoutPayloads{handler.journalRepo}
		handler.startSlots = make(chan struct{}, 1)
		handler.tracker = activity.NewTracker(&config.Config{})
		return handler, spy, stored.ID()
	}

	t.Run("a start leaves the workflow open", func(t *testing.T) {
		handler, spy, id := setup(t)
		require.NoError(t, handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: id}}))
		assert.Empty(t, spy.state)
		assert.True(t, handler.tracker.Unreadable(id.String()))
	})

	t.Run("a cancel ends it", func(t *testing.T) {
		handler, spy, id := setup(t)
		require.NoError(t, handler.HandleMessage(gen.PID{}, startWorkflowMsg{args: WorkflowHandlerInitArgs{workflowID: id, cancel: true}}))
		assert.Equal(t, internalworkflow.StateCancelled, spy.state)
		assert.False(t, handler.tracker.Unreadable(id.String()))
		entries, err := handler.journalRepo.LoadSteps(id.String())
		require.NoError(t, err)
		assert.Len(t, entries, 2, "the end is added to the steps that are still known")
	})
}

type claimedSignals struct {
	repositories.SignalRepository
	pending  []*signals.Signal
	released int
}

func (s *claimedSignals) ClaimPending(string, int) ([]*signals.Signal, error) {
	return s.pending, nil
}

func (s *claimedSignals) Release(int64) error {
	s.released++
	return nil
}

// noInstanceProcess reaches every process but the instances of workflows.
type noInstanceProcess struct{ queueProcess }

func (p *noInstanceProcess) Send(to any, message any) error {
	if to != gen.Atom(actornames.WorkflowSupervisorName) {
		return gen.ErrProcessUnknown
	}
	return p.queueProcess.Send(to, message)
}

func TestSignalDispatcher_CancelOfAWorkflowWithoutHistoryGoesToTheSupervisor(t *testing.T) {
	for _, unreadable := range []bool{true, false} {
		id := workflow.NewID()
		sig, err := signals.NewCancel(messaging.CancelWorkflowMessage{WorkflowID: id})
		require.NoError(t, err)
		store := &claimedSignals{pending: []*signals.Signal{sig}}
		process := &noInstanceProcess{queueProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}}
		dispatcher := &SignalDispatcherActor{config: &config.Config{}, store: store, tracker: activity.NewTracker(&config.Config{})}
		dispatcher.Process = process
		dispatcher.tracker.SetUnreadable("another", true)
		dispatcher.tracker.SetUnreadable(id.String(), unreadable)

		require.NoError(t, dispatcher.HandleMessage(gen.PID{}, signalPollNowMsg{}))

		if unreadable {
			assert.Len(t, process.sent, 1)
			assert.Zero(t, store.released)
		} else {
			assert.Empty(t, process.sent)
			assert.Equal(t, 1, store.released)
		}
	}
}
