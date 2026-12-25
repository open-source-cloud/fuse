package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

type retryProcess struct {
	subwfProcess
	later []any
}

func (*retryProcess) PID() gen.PID { return gen.PID{} }

func (p *retryProcess) SendAfter(_ any, message any, _ time.Duration) (gen.CancelFunc, error) {
	p.later = append(p.later, message)
	return func() bool { return true }, nil
}

// The client was told that the workflow was accepted before its processes started.
func TestWorkflowSupervisor_RetryStart_KeepsTheTriggerUntilTheLastAttempt(t *testing.T) {
	process := &retryProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	a := &WorkflowSupervisor{queuedTriggers: map[workflow.ID]struct{}{}}
	a.Process = process
	trigger := requeuedTrigger{message: messaging.NewTriggerWorkflowMessage("schema", "wf-1"), slotKey: "customer"}

	a.retryStart("wf-1", trigger)

	trigger.failedStarts = 1
	assert.Equal(t, []any{trigger}, process.later)
	assert.Contains(t, a.queuedTriggers, workflow.ID("wf-1"), "a second trigger for it is a duplicate")

	trigger.failedStarts = maxStartAttempts - 1
	a.retryStart("wf-1", trigger)
	assert.Len(t, process.later, 1, "it gives up in the end")
}

// The recovery and the claim sweep send a trigger without the input the key is read from.
func TestWorkflowSupervisor_SlotKey_ReadsTheSavedInput(t *testing.T) {
	journals := repositories.NewMemoryJournalRepository()
	assert.NoError(t, journals.Append("wf-1", internalworkflow.JournalEntry{
		Sequence: 1, Type: internalworkflow.JournalStateChanged, State: internalworkflow.StateUntriggered,
		Input: map[string]any{"customer": "acme"},
	}))
	a := &WorkflowSupervisor{journalRepository: journals}
	a.Process = &subwfProcess{log: &subwfLog{}}

	key := a.slotKey("input.customer", messaging.TriggerWorkflowMessage{WorkflowID: "wf-1"}, nil)

	want, err := internalworkflow.ConcurrencyKey("input.customer", map[string]any{"customer": "acme"})
	assert.NoError(t, err)
	assert.NotEmpty(t, want)
	assert.Equal(t, want, key)
}

func TestWorkflowSupervisor_CancelOfAQueuedTriggerIsKeptForItsNextTry(t *testing.T) {
	store := &storedSignals{}
	a := &WorkflowSupervisor{
		queuedTriggers:    map[workflow.ID]struct{}{"wf-1": {}},
		cancelledTriggers: map[workflow.ID]struct{}{},
		signalStore:       store,
	}
	a.Process = &elsewhereProcess{subwfProcess{log: &subwfLog{}}}

	err := a.HandleMessage(gen.PID{}, messaging.NewCancelWorkflowMessage("wf-1", "test"))

	assert.NoError(t, err)
	assert.Contains(t, a.cancelledTriggers, workflow.ID("wf-1"))
	assert.Empty(t, store.all, "no other replica has it")
}
