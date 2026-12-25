package actors

import (
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type failingDebounces struct {
	repositories.DebounceRepository
}

func (failingDebounces) Join(string, repositories.DebounceRequest) (repositories.DebounceState, string, error) {
	return 0, "", errors.New("database not reachable")
}

func newDebounceHandler(t *testing.T, debounces repositories.DebounceRepository) (*WorkflowHandler, *queueProcess) {
	t.Helper()
	handler, process := newSlotHandler(t, repositories.NewMemorySlotRepository())
	handler.workflow.Schema().Concurrency = nil
	handler.workflow.Schema().Debounce = &internalworkflow.DebounceConfig{
		Key: "input.customerId", Wait: internalworkflow.FlexibleDuration(time.Millisecond),
	}
	handler.debounces = debounces
	return handler, process
}

func TestWorkflowHandler_Debounce_TheLatestEventTakesThePlaceOfTheOthers(t *testing.T) {
	debounces := repositories.NewMemoryDebounceRepository()
	first, firstProcess := newDebounceHandler(t, debounces)
	other, otherProcess := newDebounceHandler(t, debounces)
	second, secondProcess := newDebounceHandler(t, debounces)

	require.False(t, first.enterDebounce(slotArgs(first, "a")))
	require.False(t, other.enterDebounce(slotArgs(other, "b")))
	require.False(t, second.enterDebounce(slotArgs(second, "a")))

	waits := func(h *WorkflowHandler) []subwfSent {
		return []subwfSent{
			{to: gen.Atom(actornames.ConcurrencyQueueName), message: debounceWaitsMsg{}},
			{to: h.Parent(), message: messaging.NewWorkflowCompletedMessage(h.workflow.ID(), "waiting-for-debounce")},
		}
	}
	assert.Equal(t, waits(first), firstProcess.sent)
	assert.Equal(t, waits(other), otherProcess.sent)
	require.Len(t, secondProcess.sent, 3)
	assert.Equal(t, subwfSent{
		to:      gen.Atom(actornames.WorkflowSupervisorName),
		message: admittedWorkflow{schemaID: first.workflow.Schema().ID, workflowID: first.workflow.ID(), cancel: true},
	}, secondProcess.sent[0])
	assert.Equal(t, waits(second), secondProcess.sent[1:])
}

// The message that ends a joined workflow can be lost with its replica. The sweep then starts it.
func TestWorkflowHandler_Debounce_AJoinedWorkflowNeverRuns(t *testing.T) {
	debounces := repositories.NewMemoryDebounceRepository()
	first, _ := newDebounceHandler(t, debounces)
	args := slotArgs(first, "a")
	require.False(t, first.enterDebounce(args))
	second, _ := newDebounceHandler(t, debounces)
	require.False(t, second.enterDebounce(slotArgs(second, "a")))
	first.waitsIn = nil

	require.False(t, first.enterDebounce(args))

	assert.Equal(t, internalworkflow.StateCancelled, first.workflow.State())
}

func TestWorkflowHandler_Debounce_RunsWhenTheWindowIsClosed(t *testing.T) {
	debounces := repositories.NewMemoryDebounceRepository()
	handler, _ := newDebounceHandler(t, debounces)
	args := slotArgs(handler, "a")
	require.False(t, handler.enterDebounce(args))
	time.Sleep(2 * time.Millisecond)
	closed, err := debounces.Close("node")
	require.NoError(t, err)
	require.Len(t, closed, 1)

	assert.True(t, handler.enterDebounce(args))
}

func TestWorkflowHandler_Debounce_LeavesOthersAlone(t *testing.T) {
	tests := map[string]func(t *testing.T, h *WorkflowHandler){
		"no debounce":     func(_ *testing.T, h *WorkflowHandler) { h.workflow.Schema().Debounce = nil },
		"already running": func(_ *testing.T, h *WorkflowHandler) { h.workflow.SetState(internalworkflow.StateRunning) },
		"a sub-workflow": func(t *testing.T, h *WorkflowHandler) {
			require.NoError(t, h.workflowRepository.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{
				ParentWorkflowID: "parent", ParentExecID: workflow.NewExecID(1), ChildWorkflowID: h.workflow.ID(),
			}))
		},
		"a replay": func(_ *testing.T, h *WorkflowHandler) {
			h.workflow.Journal().LoadFrom([]internalworkflow.JournalEntry{{Sequence: 1, Type: internalworkflow.JournalReplayInput}})
		},
	}
	for name, arrange := range tests {
		t.Run(name, func(t *testing.T) {
			handler, process := newDebounceHandler(t, failingDebounces{})
			args := slotArgs(handler, "a")
			arrange(t, handler)

			assert.True(t, handler.enterDebounce(args))
			assert.Empty(t, process.sent)
		})
	}
}

func TestWorkflowHandler_Debounce_TriesAgainAfterAStorageError(t *testing.T) {
	handler, process := newDebounceHandler(t, failingDebounces{})
	args := slotArgs(handler, "a")

	assert.False(t, handler.enterDebounce(args))

	assert.Equal(t, []any{startWorkflowMsg{args: args}}, process.scheduled)
}

func TestWorkflowHandler_Debounce_CancelWhileItWaits(t *testing.T) {
	debounces := repositories.NewMemoryDebounceRepository()
	handler, _ := newDebounceHandler(t, debounces)
	require.False(t, handler.enterDebounce(slotArgs(handler, "a")))

	require.NoError(t, handler.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(handler.workflow.ID(), "test")))

	assert.Equal(t, internalworkflow.StateCancelled, handler.workflow.State())
	open, err := debounces.AnyOpen()
	require.NoError(t, err)
	assert.False(t, open)
}

func TestWorkflowHandler_ConcurrencyLimit_PriorityComesFromTheInput(t *testing.T) {
	handler, _ := newSlotHandler(t, repositories.NewMemorySlotRepository())
	handler.workflow.Schema().Concurrency.Priority = `input.customerId == "vip" ? 60 : 0`
	slotArgs(handler, "vip")
	assert.Equal(t, 60, handler.slotRequest().Priority)

	handler.workflow.Schema().Concurrency.Priority = "input.customerId"
	assert.Equal(t, 0, handler.slotRequest().Priority, "a text is no priority")
}
