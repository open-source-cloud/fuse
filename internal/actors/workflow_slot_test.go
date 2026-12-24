package actors

import (
	"errors"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type failingSlots struct{ repositories.SlotRepository }

func (failingSlots) Acquire(repositories.SlotRequest) (bool, error) {
	return false, errors.New("database not reachable")
}

func newSlotHandler(t *testing.T, slots repositories.SlotRepository) (*WorkflowHandler, *queueProcess) {
	t.Helper()
	handler, _ := newTerminalHandler(t)
	handler.workflow.Schema().Concurrency = &workflow.ConcurrencyConfig{Limit: 1, Key: "input.customerId"}
	process := &queueProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	handler.Process = process
	handler.slots = slots
	return handler, process
}

// slotArgs accepts the workflow for the customer. The arguments have no input, as when another
// replica starts it from what is stored.
func slotArgs(h *WorkflowHandler, customer string) WorkflowHandlerInitArgs {
	h.workflow.Accept(map[string]any{"customerId": customer})
	return WorkflowHandlerInitArgs{workflowID: h.workflow.ID()}
}

func TestWorkflowHandler_ConcurrencyLimit_CountsEachCustomer(t *testing.T) {
	slots := repositories.NewMemorySlotRepository()
	first, _ := newSlotHandler(t, slots)
	second, waiting := newSlotHandler(t, slots)
	other, _ := newSlotHandler(t, slots)

	assert.True(t, first.enterConcurrencyLimit(slotArgs(first, "a")))
	assert.True(t, other.enterConcurrencyLimit(slotArgs(other, "b")))
	require.False(t, second.enterConcurrencyLimit(slotArgs(second, "a")))

	require.Len(t, waiting.sent, 2)
	assert.Equal(t, gen.Atom(actornames.ConcurrencyQueueName), waiting.sent[0].to)
	assert.Equal(t, messaging.NewWorkflowCompletedMessage(second.workflow.ID(), "waiting-for-slot"), waiting.sent[1].message)

	first.workflow.SetState(internalworkflow.StateFinished)
	first.sendWorkflowCompleted()
	admitted, err := slots.Admit("node", second.workflow.Schema().ID, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{second.workflow.ID().String()}, admitted)
}

// A replica can stop after its workflow got a slot and before it saved that the workflow runs.
// Another one then starts it from the saved journal.
func TestWorkflowHandler_ConcurrencyLimit_CountsOnceWhenAnotherReplicaStartsIt(t *testing.T) {
	slots := repositories.NewMemorySlotRepository()
	accepted, _ := newSlotHandler(t, slots)
	args := slotArgs(accepted, "a")
	require.True(t, accepted.enterConcurrencyLimit(args))
	taken, _ := newSlotHandler(t, slots)
	taken.workflow = accepted.workflow
	next, _ := newSlotHandler(t, slots)

	require.True(t, taken.enterConcurrencyLimit(args))
	require.False(t, next.enterConcurrencyLimit(slotArgs(next, "a")))
	assert.Equal(t, "a", taken.slotRequest().Key)

	taken.releaseSlot()
	admitted, err := slots.Admit("node", next.workflow.Schema().ID, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{next.workflow.ID().String()}, admitted, "one release frees the only slot it held")
}

func TestWorkflowHandler_ConcurrencyLimit_CountsARunningWorkflowWithoutWaiting(t *testing.T) {
	slots := repositories.NewMemorySlotRepository()
	first, _ := newSlotHandler(t, slots)
	require.True(t, first.enterConcurrencyLimit(slotArgs(first, "")))

	resumed, _ := newSlotHandler(t, slots)
	resumed.workflow.SetState(internalworkflow.StateSleeping)

	assert.True(t, resumed.enterConcurrencyLimit(WorkflowHandlerInitArgs{workflowID: resumed.workflow.ID()}))
	assert.True(t, resumed.holdsSlot)
}

func TestWorkflowHandler_ConcurrencyLimit_TriesAgainAfterAStorageError(t *testing.T) {
	handler, process := newSlotHandler(t, failingSlots{})
	args := slotArgs(handler, "a")

	assert.False(t, handler.enterConcurrencyLimit(args))

	assert.Equal(t, []any{startWorkflowMsg{args: args}}, process.scheduled)
	assert.Nil(t, handler.workflow)
}

func TestWorkflowHandler_CancelWhileItEntersTheQueue(t *testing.T) {
	setup := func(t *testing.T) (*WorkflowHandler, *queueProcess, *repositories.MemorySlotRepository) {
		slots := repositories.NewMemorySlotRepository()
		first, _ := newSlotHandler(t, slots)
		require.True(t, first.enterConcurrencyLimit(slotArgs(first, "a")))
		waiting, process := newSlotHandler(t, slots)
		require.False(t, waiting.enterConcurrencyLimit(slotArgs(waiting, "a")))
		process.sent = nil
		return waiting, process, slots
	}

	t.Run("it waits", func(t *testing.T) {
		handler, _, slots := setup(t)
		require.NoError(t, handler.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage(handler.workflow.ID(), "test")))
		assert.Equal(t, internalworkflow.StateCancelled, handler.workflow.State())
		trace, err := handler.traceRepo.FindByWorkflowID(handler.workflow.ID().String())
		require.NoError(t, err)
		assert.Equal(t, internalworkflow.StateCancelled, trace.Status)
		assert.False(t, trace.TriggeredAt.IsZero(), "MySQL refuses a zero date")
		schemas, err := slots.SchemasWaiting()
		require.NoError(t, err)
		assert.Empty(t, schemas)
	})

	t.Run("it was admitted meanwhile", func(t *testing.T) {
		handler, process, slots := setup(t)
		_, err := slots.Admit("node", handler.workflow.Schema().ID, 0)
		require.NoError(t, err)
		msg := messaging.NewCancelWorkflowMessage(handler.workflow.ID(), "test")
		require.NoError(t, handler.HandleMessage(gen.PID{}, msg))
		assert.Equal(t, []subwfSent{{to: gen.Atom(actornames.WorkflowSupervisorName), message: msg}}, process.sent)
	})
}

func TestStorableSlotKey(t *testing.T) {
	long := strings.Repeat("é", maxSlotKeyLength)
	tests := []struct {
		name, key string
		hashed    bool
	}{
		{name: "empty", key: ""},
		{name: "ordinary", key: "customer-1"},
		{name: "as long as the column", key: long},
		{name: "longer than the column", key: long + "é", hashed: true},
		{name: "not text", key: "a\xff", hashed: true},
		{name: "with a zero byte", key: "a\x00", hashed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := storableSlotKey(tt.key)
			if tt.hashed {
				assert.True(t, strings.HasPrefix(got, "sha256:"))
				assert.Len(t, got, len("sha256:")+64)
				return
			}
			assert.Equal(t, tt.key, got)
		})
	}
}
