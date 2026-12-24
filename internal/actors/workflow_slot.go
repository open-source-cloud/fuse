package actors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// startRetryDelay is the wait before a start is tried again after a storage error.
	startRetryDelay = time.Second
	// maxSlotKeyLength is the size of the column that holds the concurrency key.
	maxSlotKeyLength = 255
)

func queuedInputKey(id workflow.ID) string {
	return fmt.Sprintf("workflows/%s/trigger-input.json", id)
}

// saveQueuedInput stores the trigger input of a workflow that may have to wait for a slot, because
// another replica, or this one after a restart, may start it.
func (a *WorkflowHandler) saveQueuedInput(input map[string]any) error {
	if a.workflow.Schema().Concurrency == nil || len(input) == 0 {
		return nil
	}
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	return a.objectStore.Put(context.Background(), queuedInputKey(a.workflow.ID()), data)
}

func (a *WorkflowHandler) loadQueuedInput() (map[string]any, error) {
	data, err := a.objectStore.Get(context.Background(), queuedInputKey(a.workflow.ID()))
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var input map[string]any
	err = json.Unmarshal(data, &input)
	return input, err
}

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
// already ran is only counted again.
func (a *WorkflowHandler) enterConcurrencyLimit(args WorkflowHandlerInitArgs) bool {
	if a.workflow.Schema().Concurrency == nil && a.workflow.State() != internalworkflow.StateUntriggered {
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

	if len(args.input) == 0 {
		input, err := a.loadQueuedInput()
		if err != nil {
			a.Log().Error("failed to load the input of workflow %s: %s", args.workflowID, err)
			a.startLater(args)
			return false
		}
		a.workflow.SetTriggerInput(input)
		args.input = input
	}
	if a.workflow.Schema().Concurrency == nil {
		return true
	}
	acquired, err := a.slots.Acquire(a.slotRequest(args.input))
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
	a.waitsForSlot = true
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
	input, err := a.loadQueuedInput()
	if err != nil {
		a.Log().Warning("failed to load the input of workflow %s for its concurrency key: %s", a.workflow.ID(), err)
	}
	if err := a.slots.Take(a.slotRequest(input)); err != nil {
		a.Log().Error("workflow %s runs without counting against its concurrency limit: %s", a.workflow.ID(), err)
		return
	}
	a.holdsSlot = true
}

func (a *WorkflowHandler) slotRequest(input map[string]any) repositories.SlotRequest {
	limit := a.workflow.Schema().Concurrency
	key, err := internalworkflow.ConcurrencyKey(limit.Key, input)
	if err != nil {
		a.Log().Warning("workflow %s shares the concurrency limit of runs without a key: %s", a.workflow.ID(), err)
	}
	return repositories.SlotRequest{
		WorkflowID: a.workflow.ID().String(),
		SchemaID:   a.workflow.Schema().ID,
		Key:        storableSlotKey(key),
		Limit:      limit.Limit,
	}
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
		a.Log().Warning("ignoring %s: workflow %s waits for a concurrency slot", msg.Type, a.workflow.ID())
		return
	}
	waiting, err := a.slots.Leave(resolveNodeID(a.config), a.workflow.ID().String())
	switch {
	case err != nil:
		a.Log().Error("failed to cancel waiting workflow %s: %s", a.workflow.ID(), err)
	case waiting:
		a.waitsForSlot = false
		a.startRootSpan()
		a.cancelWorkflow()
	default:
		// It was admitted meanwhile, so the cancel is for the next instance.
		if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
			a.Log().Error("failed to pass on the cancel of workflow %s: %s", a.workflow.ID(), err)
		}
	}
}
