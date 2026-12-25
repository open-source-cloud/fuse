package actors

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode/utf8"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	// startRetryDelay is the wait before a start is tried again after a storage error.
	startRetryDelay = time.Second
	// maxSlotKeyLength is the size of the column that holds the concurrency key.
	maxSlotKeyLength = 255
)

// startLater tries the whole start again after a storage error.
func (a *WorkflowHandler) startLater(args WorkflowHandlerInitArgs) {
	a.workflow = nil
	if _, err := a.SendAfter(a.PID(), startWorkflowMsg{args: args}, startRetryDelay); err != nil {
		a.Log().Error("failed to schedule another start of workflow %s: %s", args.workflowID, err)
		a.stopInstance(args.workflowID, "start-failed")
	}
}

// enterConcurrencyLimit reports whether the workflow may run now under the concurrency limit of its
// schema. If not, the workflow stays saved in the queue and this instance stops: the
// ConcurrencyQueue of some replica starts it when it is its turn (ADR-0084). A workflow that
// already ran is only counted again. The journal must be loaded, because it has the input.
func (a *WorkflowHandler) enterConcurrencyLimit(args WorkflowHandlerInitArgs) bool {
	if a.workflow.Schema().Concurrency == nil {
		return true
	}
	switch a.workflow.State() {
	case internalworkflow.StateUntriggered:
	case internalworkflow.StateRunning, internalworkflow.StateSleeping:
		a.takeSlot()
		return true
	default:
		return true // an ended workflow that a manual retry is about to continue
	}

	acquired, err := a.slots.Acquire(a.slotRequest())
	if err != nil {
		a.Log().Error("failed to get a concurrency slot for workflow %s: %s", args.workflowID, err)
		a.startLater(args)
		return false
	}
	if acquired {
		a.holdsSlot = true
		return true
	}
	a.Log().Info("workflow %s waits: the concurrency limit of schema %s is reached", args.workflowID, a.workflow.Schema().ID)
	a.waitsIn = a.slots
	a.notifyQueue()
	a.stopInstance(args.workflowID, "waiting-for-slot")
	return false
}

// takeSlot counts a workflow that goes on after a restart or a manual retry. It does not wait, so
// the limit can be passed until enough of the others end.
func (a *WorkflowHandler) takeSlot() {
	if a.workflow.Schema().Concurrency == nil || a.holdsSlot {
		return
	}
	if err := a.slots.Take(a.slotRequest()); err != nil {
		a.Log().Error("workflow %s runs without counting against its concurrency limit: %s", a.workflow.ID(), err)
		return
	}
	a.holdsSlot = true
}

func (a *WorkflowHandler) slotRequest() repositories.SlotRequest {
	input := a.savedInput()
	limit := a.workflow.Schema().Concurrency
	key, err := internalworkflow.ConcurrencyKey(limit.Key, input)
	if err != nil {
		a.Log().Warning("workflow %s shares the concurrency limit of runs without a key: %s", a.workflow.ID(), err)
	}
	priority, err := internalworkflow.ConcurrencyPriority(limit.Priority, input)
	if err != nil {
		a.Log().Warning("workflow %s has the priority 0: %s", a.workflow.ID(), err)
	}
	return repositories.SlotRequest{
		WorkflowID: a.workflow.ID().String(),
		SchemaID:   a.workflow.Schema().ID,
		Key:        storableSlotKey(key),
		Limit:      limit.Limit,
		Priority:   priority,
	}
}

// savedInput returns the trigger input from the journal.
func (a *WorkflowHandler) savedInput() map[string]any {
	entries := a.workflow.Journal().Entries()
	input, accepted := internalworkflow.AcceptedInput(entries)
	if !accepted {
		input, _ = internalworkflow.TriggerInput(entries) // saved by an older version
	}
	return input
}

// storableSlotKey replaces a key that the database cannot hold with its hash.
func storableSlotKey(key string) string {
	if utf8.RuneCountInString(key) <= maxSlotKeyLength && utf8.ValidString(key) && !strings.ContainsRune(key, 0) {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// releaseSlot frees the slot of an ended workflow and lets the queue give it out.
func (a *WorkflowHandler) releaseSlot() {
	if !a.holdsSlot {
		return
	}
	a.holdsSlot = false
	if err := a.slots.Release(a.workflow.ID().String()); err != nil {
		// With a database an ended workflow no longer counts, so nothing stays blocked.
		a.Log().Error("failed to release the concurrency slot of workflow %s: %s", a.workflow.ID(), err)
	}
	a.notifyQueue()
}

func (a *WorkflowHandler) notifyQueue() {
	if err := a.Send(gen.Atom(actornames.ConcurrencyQueueName), concurrencyQueueNowMsg{}); err != nil {
		a.Log().Error("failed to notify the concurrency queue: %s", err)
	}
}

// handleMsgWhileWaiting handles what arrives between entering the queue and the end of this instance.
func (a *WorkflowHandler) handleMsgWhileWaiting(msg messaging.Message) {
	if msg.Type != messaging.CancelWorkflow {
		a.Log().Warning("ignoring %s: workflow %s waits for its turn", msg.Type, a.workflow.ID())
		return
	}
	waiting, err := a.waitsIn.Leave(resolveNodeID(a.config), a.workflow.ID().String())
	switch {
	case err != nil:
		a.Log().Error("failed to cancel waiting workflow %s: %s", a.workflow.ID(), err)
	case waiting:
		a.waitsIn = nil
		a.startRootSpan()
		a.cancelWorkflow(false)
	default:
		// It was admitted meanwhile, so the cancel is for the next instance.
		if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
			a.Log().Error("failed to pass on the cancel of workflow %s: %s", a.workflow.ID(), err)
		}
	}
}
