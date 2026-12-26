package actors

import (
	"errors"
	"fmt"
	"time"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// No step of a workflow starts before what came before it is stored (ADR-0105). While the storage does
// not answer, the workflow waits with its results in memory. When it cannot store them at all, as when
// another replica took the workflow over, this instance ends without doing anything more.

var (
	errOwnedElsewhere = errors.New("another replica runs the workflow")
	errEngineStops    = errors.New("the engine is stopping")
)

// The pauses between two tries of a request that the storage did not answer, and between two lines in
// the log about it.
const (
	firstStorePause   = 100 * time.Millisecond
	longestStorePause = time.Second
	storeLogPause     = 30 * time.Second
)

// instanceLeft is the panic that ends the handling of a message at once after leave. The code that
// stores something and then goes on is in many places, and none of them may go on.
type instanceLeft struct{}

// recoverLeft ends the unwinding that leave began.
func (a *WorkflowHandler) recoverLeft() {
	if !a.leaving {
		return
	}
	if reason := recover(); reason != nil && reason != (instanceLeft{}) {
		panic(reason)
	}
}

// leave stops this instance without touching the stored workflow, because err kept it from storing
// something. It does not return.
func (a *WorkflowHandler) leave(err error) {
	id := a.workflow.ID()
	a.leaving = true
	a.executionTimer.CancelAll()
	a.callOffRetries()
	if a.rootSpan != nil {
		a.fuseMetrics.WorkflowsActive.Dec()
		a.rootSpan.End()
	}
	switch {
	case errors.Is(err, errEngineStops):
		a.Log().Info("workflow %s stops here: %s", id, err)
	case errors.Is(err, errOwnedElsewhere), errors.Is(err, repositories.ErrJournalConflict):
		a.Log().Warning("workflow %s stops here and goes on in another instance: %s", id, err)
	case a.failing:
		a.Log().Error("workflow %s stays open, because its end cannot be stored: %s", id, err)
		a.tracker.SetUnreadable(id.String(), true)
	default:
		a.Log().Error("workflow %s ends in error, because a result cannot be stored: %s", id, err)
		a.failAgain(id, fmt.Sprintf("a result could not be stored: %s", err))
	}
	a.stopInstance(id, "left")
	panic(instanceLeft{})
}

// failAgain asks for another instance that ends the workflow in error. It starts from what is stored, so
// it knows which steps to undo.
func (a *WorkflowHandler) failAgain(id workflow.ID, reason string) {
	msg := admittedWorkflow{schemaID: a.workflow.Schema().ID, workflowID: id, failure: reason}
	if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
		a.Log().Error("failed to ask for the end of workflow %s: %s", id, err)
	}
}

// persistWorkflowState persists both the journal and the workflow state to the repository.
// Call this after any state transition that should be visible to external queries (e.g. running → sleeping).
func (a *WorkflowHandler) persistWorkflowState() {
	a.persistJournal()
	a.storeOrLog("state", func() error { return a.workflowRepository.Save(a.workflow) })
	a.waiting.Changed(a.workflow.ID().String())
}

// persistJournal stores the new entries of the journal. It only returns when they are stored.
func (a *WorkflowHandler) persistJournal() {
	newEntries := a.workflow.Journal().NewEntries()
	if len(newEntries) == 0 {
		return
	}
	if err := a.store(func() error { return a.journalRepo.Append(a.workflow.ID().String(), newEntries...) }); err != nil {
		a.leave(err)
	}
	a.workflow.Journal().MarkPersisted()
}

// storeOrLog stores something that the journal can bring back. When the database refuses it, the
// workflow goes on.
func (a *WorkflowHandler) storeOrLog(what string, write func() error) {
	err := a.store(write)
	if err != nil && !a.leaves(err) {
		a.Log().Error("failed to store the %s of workflow %s: %s", what, a.workflow.ID(), err)
	}
}

// leaves stops this instance when err says that the workflow goes on elsewhere or later.
func (a *WorkflowHandler) leaves(err error) bool {
	if !errors.Is(err, errOwnedElsewhere) && !errors.Is(err, errEngineStops) {
		return false
	}
	a.leave(err)
	return true
}

// store makes a write, again and again while the storage does not answer. Before each try it makes sure
// that the workflow still belongs to this node.
func (a *WorkflowHandler) store(write func() error) error {
	return a.waitForStorage(a.workflow.ID(), func() error {
		if err := a.keepClaim(); err != nil {
			return err
		}
		return write()
	})
}

// waitForStorage repeats a request until the storage answers it, or until the engine stops.
func (a *WorkflowHandler) waitForStorage(id workflow.ID, request func() error) error {
	var started, logged time.Time
	for pause := firstStorePause; ; pause = min(2*pause, longestStorePause) {
		err := request()
		if !repositories.Unavailable(err) {
			if !started.IsZero() && err == nil {
				a.Log().Info("workflow %s goes on after it waited %s for the storage", id, time.Since(started).Round(time.Millisecond))
			}
			return err
		}
		if a.tracker.Stopping() {
			return fmt.Errorf("%w: %w", errEngineStops, err)
		}
		now := time.Now()
		if started.IsZero() {
			started = now
		}
		if now.Sub(logged) >= storeLogPause {
			logged = now
			a.Log().Warning("workflow %s waits for the storage: %s", id, err)
		}
		time.Sleep(pause)
	}
}

// keepClaim claims the workflow again when this node was silent for so long that the others may have
// taken it for dead and its workflows for free.
func (a *WorkflowHandler) keepClaim() error {
	if !a.config.HA.Enabled {
		return nil
	}
	if silences := a.tracker.Silences(); silences == a.silences && !a.tracker.HeartbeatOlderThan(a.config.HA.LeaseTimeout/2) {
		return nil
	}
	owned, err := a.claim(a.workflow.ID())
	if err != nil {
		return err
	}
	if !owned {
		return errOwnedElsewhere
	}
	return nil
}

// claim claims a workflow for this node and reports whether it got it. Every error is one of the storage.
func (a *WorkflowHandler) claim(id workflow.ID) (bool, error) {
	a.refreshHeartbeat()
	silences := a.tracker.Silences()
	owned, err := a.claimRepo.ClaimWorkflow(resolveNodeID(a.config), id.String())
	if err != nil {
		return false, fmt.Errorf("%w: claim: %w", repositories.ErrUnavailable, err)
	}
	if owned {
		a.silences = silences
	}
	return owned, nil
}
