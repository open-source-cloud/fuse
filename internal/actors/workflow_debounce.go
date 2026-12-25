package actors

import (
	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// waitingPlace is where a saved workflow waits for its turn: the concurrency queue or a debounce.
type waitingPlace interface {
	Leave(nodeID, workflowID string) (bool, error)
}

// enterDebounce reports whether the workflow may go on under the debounce of its schema (ADR-0094).
// If not, either it stays saved until its window closes, and the ConcurrencyQueue of some replica
// starts it, or a later event took its place and it ends here. The journal must be loaded, because it
// has the input.
func (a *WorkflowHandler) enterDebounce(args WorkflowHandlerInitArgs) bool {
	if a.workflow.Schema().Debounce == nil || a.workflow.State() != internalworkflow.StateUntriggered {
		return true
	}
	applies, err := a.debounceApplies()
	if err != nil {
		a.Log().Error("failed to read what started workflow %s: %s", args.workflowID, err)
		a.startLater(args)
		return false
	}
	if !applies {
		return true
	}
	state, replaced, err := a.debounces.Join(resolveNodeID(a.config), a.debounceRequest())
	if err != nil {
		a.Log().Error("failed to debounce workflow %s: %s", args.workflowID, err)
		a.startLater(args)
		return false
	}
	switch state {
	case repositories.DebounceReady:
		return true
	case repositories.DebounceJoined:
		a.Log().Info("workflow %s does not run: its event was joined into a later one", args.workflowID)
		a.startRootSpan()
		a.cancelWorkflow(false)
		return false
	default:
		if replaced != "" {
			a.endReplaced(workflow.ID(replaced))
		}
		a.waitsIn = a.debounces
		if err := a.Send(gen.Atom(actornames.ConcurrencyQueueName), debounceWaitsMsg{}); err != nil {
			a.Log().Error("failed to notify the concurrency queue: %s", err)
		}
		a.stopInstance(args.workflowID, "waiting-for-debounce")
		return false
	}
}

// debounceApplies is false for what no repeated event started: a sub-workflow, whose parent waits for
// it, and a replay, which was asked for by name.
func (a *WorkflowHandler) debounceApplies() (bool, error) {
	if internalworkflow.IsReplay(a.workflow.Journal().Entries()) {
		return false, nil
	}
	parent, err := a.startedBy(a.workflow.ID())
	return parent == nil, err
}

func (a *WorkflowHandler) debounceRequest() repositories.DebounceRequest {
	debounce := a.workflow.Schema().Debounce
	key, err := internalworkflow.ConcurrencyKey(debounce.Key, a.savedInput())
	if err != nil {
		a.Log().Warning("workflow %s is joined with the events without a key: %s", a.workflow.ID(), err)
	}
	return repositories.DebounceRequest{
		WorkflowID: a.workflow.ID().String(),
		SchemaID:   a.workflow.Schema().ID,
		Key:        storableSlotKey(key),
		Wait:       debounce.Wait.Duration(),
		MaxWait:    debounce.Limit(),
	}
}

// endReplaced has the supervisor end the workflow whose place this one took. If the message is lost,
// the claim sweep or the recovery starts that workflow, which then finds that it was joined.
func (a *WorkflowHandler) endReplaced(id workflow.ID) {
	msg := admittedWorkflow{schemaID: a.workflow.Schema().ID, workflowID: id, cancel: true}
	if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg); err != nil {
		a.Log().Error("failed to end workflow %s, which was joined into %s: %s", id, a.workflow.ID(), err)
	}
}
