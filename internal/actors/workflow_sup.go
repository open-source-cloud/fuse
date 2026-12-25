package actors

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/cluster"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/signals"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowSupervisorFactory redefines the WorkflowSupervisor supervisor actor factory type for better readability
type WorkflowSupervisorFactory ActorFactory[*WorkflowSupervisor]

// NewWorkflowSupervisorFactory a dependency injection that creates a new WorkflowSupervisor actor factory
func NewWorkflowSupervisorFactory(
	cfg *config.Config,
	workflowRepository repositories.WorkflowRepository,
	workflowInstanceSup *WorkflowInstanceSupervisorFactory,
	graphService services.GraphService,
	slots repositories.SlotRepository,
	debounces repositories.DebounceRepository,
	signalStore repositories.SignalRepository,
) *WorkflowSupervisorFactory {
	return &WorkflowSupervisorFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowSupervisor{
				config:              cfg,
				workflowRepository:  workflowRepository,
				workflowInstanceSup: workflowInstanceSup,
				graphService:        graphService,
				slots:               slots,
				debounces:           debounces,
				signalStore:         signalStore,
				workflowActors:      make(map[workflow.ID]gen.PID),
				queuedTriggers:      make(map[workflow.ID]struct{}),
			}
		},
	}
}

// WorkflowSupervisor the WorkflowSupervisor supervisor actor
type WorkflowSupervisor struct {
	act.Supervisor

	config              *config.Config
	workflowRepository  repositories.WorkflowRepository
	workflowInstanceSup *WorkflowInstanceSupervisorFactory
	graphService        services.GraphService
	slots               repositories.SlotRepository
	debounces           repositories.DebounceRepository
	signalStore         repositories.SignalRepository // nil with the memory driver

	workflowActors map[workflow.ID]gen.PID
	// queuedTriggers are triggers waiting for another try, by workflow id
	queuedTriggers map[workflow.ID]struct{}
}

// triggerRetryDelay is the pause before a trigger that could not start is tried again.
const triggerRetryDelay = 500 * time.Millisecond

// maxStartAttempts bounds the tries to start one workflow. A failed one can take 5 seconds, the
// time ergo gives a process to initialize.
const maxStartAttempts = 20

// requeuedTrigger is a trigger the supervisor sent to itself because its processes could not start.
// It is told apart from a new trigger for the same workflow, which is dropped.
type requeuedTrigger struct {
	message messaging.Message
	// failedStarts counts the tries in which the processes of the workflow did not start.
	failedStarts int
}

// admittedWorkflow asks the supervisor to start a workflow that just left the concurrency queue or its
// debounce.
type admittedWorkflow struct {
	schemaID   string
	workflowID workflow.ID
	cancel     bool // end it instead: a later event took its place (ADR-0094)
	attempt    int
}

// An instance that went into the queue may still be stopping when its workflow is admitted.
const (
	admittedRetryDelay  = 100 * time.Millisecond
	admittedMaxAttempts = 100
)

// Init invoked on a spawn Supervisor process. This is a mandatory callback for the implementation
func (a *WorkflowSupervisor) Init(_ ...any) (act.SupervisorSpec, error) {
	a.Log().Debug("starting process %s", a.PID())

	// supervisor specification
	spec := act.SupervisorSpec{
		Type: act.SupervisorTypeSimpleOneForOne,
		// children
		Children: []act.SupervisorChildSpec{
			{
				Name:    actornames.WorkflowInstanceSupervisor,
				Factory: a.workflowInstanceSup.Factory,
			},
		},
		// strategy
		Restart: act.SupervisorRestart{
			Strategy:  act.SupervisorStrategyTransient,
			Intensity: 1, // How big bursts of restarts you want to tolerate.
			Period:    5, // In seconds.
		},
		EnableHandleChild: true,
	}

	return spec, nil
}

// HandleMessage invoked if Supervisor received a message sent with gen.Process.Send(...).
// Non-nil value of the returning error will cause termination of this process.
// To stop this process normally, return gen.TerminateReasonNormal or
// gen.TerminateReasonShutdown. Any other - for abnormal termination.
func (a *WorkflowSupervisor) HandleMessage(from gen.PID, message any) error {
	if admitted, ok := message.(admittedWorkflow); ok {
		a.startAdmitted(admitted)
		return nil
	}
	if rq, requeued := message.(requeuedTrigger); requeued {
		a.handleTrigger(rq.message, &rq)
		return nil
	}
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return nil
	}
	a.Log().Debug("got message from %s - %s", from, msg.Type)

	switch msg.Type {
	case messaging.TriggerWorkflow:
		a.handleTrigger(msg, nil)
	case messaging.RecoverWorkflows:
		a.recoverWorkflows()
	case messaging.CancelWorkflow:
		cancelMsg, err := msg.CancelWorkflowMessage()
		if err != nil {
			a.Log().Error("failed to get cancel workflow message: %s", err)
			return nil
		}
		handlerName := actornames.WorkflowHandlerName(cancelMsg.WorkflowID)
		if sendErr := a.Send(gen.Atom(handlerName), message); sendErr != nil {
			a.cancelAbsent(cancelMsg)
		}
	case messaging.RetryNode:
		retryMsg, err := msg.RetryNodeMessage()
		if err != nil {
			a.Log().Error("failed to get retry node message: %s", err)
			return nil
		}
		// The handler may have terminated (workflow reached error state).
		// Try to send; if the handler doesn't exist, respawn it from the persisted state.
		handlerName := actornames.WorkflowHandlerName(retryMsg.WorkflowID)
		if sendErr := a.Send(gen.Atom(handlerName), message); sendErr != nil {
			a.Log().Info("respawning workflow actor for retry of %s", retryMsg.WorkflowID)
			wf, getErr := a.workflowRepository.Get(retryMsg.WorkflowID.String())
			if getErr != nil {
				a.Log().Error("failed to get workflow %s for retry: %s", retryMsg.WorkflowID, getErr)
				return nil
			}
			if spawnErr := a.spawnWorkflowActor(wf.Graph().ID(), retryMsg.WorkflowID, wf.Environment(), nil, false); spawnErr != nil {
				a.Log().Error("failed to respawn workflow %s for retry: %s", retryMsg.WorkflowID, spawnErr)
				return nil
			}
			// Re-send the retry message after a short delay to let the actor initialize
			if _, resendErr := a.SendAfter(gen.Atom(handlerName), message, 500*time.Millisecond); resendErr != nil {
				a.Log().Error("failed to re-send retry message to %s: %s", retryMsg.WorkflowID, resendErr)
			}
		}
	}

	return nil
}

// cancelElsewhere leaves a cancel for the replica that runs the workflow.
func (a *WorkflowSupervisor) cancelElsewhere(msg messaging.CancelWorkflowMessage) {
	if a.signalStore == nil {
		a.Log().Warning("cancel requested for unknown/finished workflow %s", msg.WorkflowID)
		return
	}
	wf, err := a.workflowRepository.Get(msg.WorkflowID.String())
	if err != nil || wf == nil || wf.State().IsTerminal() {
		a.Log().Warning("cancel requested for unknown/finished workflow %s: %v", msg.WorkflowID, err)
		return
	}
	sig, err := signals.NewCancel(msg.WorkflowID, msg.Reason)
	if err == nil {
		_, err = a.signalStore.Enqueue(sig)
		tellPeers(a, cluster.NoticeSignalStored)
	}
	if err != nil {
		a.Log().Error("failed to pass on the cancel of workflow %s: %s", msg.WorkflowID, err)
	}
}

// Terminate invoked on a termination process
func (a *WorkflowSupervisor) Terminate(reason error) {
	a.Log().Info("process terminated with reason: %s", reason)
}

// HandleInspect invoked on the request made with gen.Process.Inspect(...)
func (a *WorkflowSupervisor) HandleInspect(from gen.PID, _ ...string) map[string]string {
	a.Log().Debug("process got inspect request from %s", from)
	return nil
}

// HandleChildStart invoked when a child process starts successfully
func (a *WorkflowSupervisor) HandleChildStart(name gen.Atom, pid gen.PID) error {
	a.Log().Debug("child started: %s (pid: %s)", name, pid)
	return nil
}

// HandleChildTerminate invoked when a child process terminates.
// Cleans up the workflowActors map to free resources for completed workflows.
func (a *WorkflowSupervisor) HandleChildTerminate(name gen.Atom, pid gen.PID, reason error) error {
	a.Log().Debug("child terminated: %s (pid: %s, reason: %s)", name, pid, reason)
	for wfID, wfPID := range a.workflowActors {
		if wfPID == pid {
			delete(a.workflowActors, wfID)
			a.Log().Debug("cleaned up workflow actor for workflow %s", wfID)
			break
		}
	}
	return nil
}

// HandleEvent handles events within a WorkflowSupervisor supervisor actor context
func (a *WorkflowSupervisor) HandleEvent(event gen.MessageEvent) error {
	a.Log().Debug("received event %s", event.Event)
	return nil
}

func (a *WorkflowSupervisor) recoverWorkflows() {
	// Include untriggered: a workflow can be stranded in untriggered if its node crashed between
	// the create-Save and the running-state persist, so recovery must re-drive those too (ADR-0018).
	ids, err := a.workflowRepository.FindByState(internalworkflow.StateUntriggered, internalworkflow.StateRunning, internalworkflow.StateSleeping)
	if err != nil {
		a.Log().Error("failed to query workflows for recovery: %s", err)
		return
	}
	if len(ids) == 0 {
		a.Log().Info("no workflows to recover")
		return
	}

	a.Log().Info("recovering %d workflow(s)", len(ids))
	for _, id := range ids {
		if _, running := a.workflowActors[workflow.ID(id)]; running {
			continue // a schedule or a request started it before the recovery
		}
		wf, getErr := a.workflowRepository.Get(id)
		if getErr != nil {
			a.Log().Error("failed to get workflow %s for recovery: %s", id, getErr)
			continue
		}
		schemaID := wf.Schema().ID
		if wf.State() == internalworkflow.StateUntriggered {
			// It never started, so it starts as a new trigger does.
			a.handleTrigger(messaging.NewTriggerWorkflowMessage(schemaID, wf.ID()), nil)
			continue
		}
		if spawnErr := a.spawnWorkflowActor(schemaID, wf.ID(), wf.Environment(), nil, false); spawnErr != nil {
			a.Log().Error("failed to recover workflow %s: %s", id, spawnErr)
			a.retryStart(wf.ID(), requeuedTrigger{message: messaging.NewTriggerWorkflowMessage(schemaID, wf.ID())})
		}
	}
}

// handleTrigger starts the workflow of a trigger message. The workflow itself asks for a
// concurrency slot (ADR-0084). A trigger for a workflow that already runs here, or is about to be
// tried again, is a duplicate (for example a redelivered queue message) and is dropped. waiting is
// set when msg is that other try.
func (a *WorkflowSupervisor) handleTrigger(msg messaging.Message, waiting *requeuedTrigger) {
	triggerMsg, err := msg.TriggerWorkflowMessage()
	if err != nil {
		a.Log().Error("failed to get trigger workflow message: %s", err)
		return
	}
	id := triggerMsg.WorkflowID
	next := requeuedTrigger{message: msg}
	if waiting != nil {
		next = *waiting
		delete(a.queuedTriggers, id)
	}
	if _, running := a.workflowActors[id]; running {
		a.Log().Info("dropping duplicate trigger for workflow %s: it already runs here", id)
		return
	}
	if _, queued := a.queuedTriggers[id]; queued {
		a.Log().Info("dropping duplicate trigger for workflow %s: it is about to be tried again", id)
		return
	}
	if _, gErr := a.graphService.FindByID(triggerMsg.SchemaID); errors.Is(gErr, repositories.ErrGraphNotFound) {
		a.Log().Error("dropping trigger for workflow %s: schema %s not found", id, triggerMsg.SchemaID)
		return
	}

	if err := a.spawnWorkflowActor(triggerMsg.SchemaID, id, triggerMsg.Environment, triggerMsg.Input, false); err != nil {
		a.Log().Error("failed to spawn workflow actor for schema id %s : %s", triggerMsg.SchemaID, err)
		a.retryStart(id, next)
	}
}

// startAdmitted starts a workflow that got its slot, once the instance that put it in the queue is
// gone.
func (a *WorkflowSupervisor) startAdmitted(msg admittedWorkflow) {
	if _, stopping := a.workflowActors[msg.workflowID]; !stopping {
		// The workflow is saved, so its environment and input come from there.
		if err := a.spawnWorkflowActor(msg.schemaID, msg.workflowID, "", nil, msg.cancel); err != nil {
			a.Log().Error("failed to start workflow %s from the queue: %s", msg.workflowID, err)
			a.retryStart(msg.workflowID, requeuedTrigger{message: messaging.NewTriggerWorkflowMessage(msg.schemaID, msg.workflowID)})
		}
		return
	}
	msg.attempt++
	if msg.attempt > admittedMaxAttempts {
		a.Log().Warning("workflow %s left the queue and already has an instance here", msg.workflowID)
		return
	}
	if _, err := a.SendAfter(a.PID(), msg, admittedRetryDelay); err != nil {
		a.Log().Error("failed to schedule the start of workflow %s: %s", msg.workflowID, err)
	}
}

// retryStart puts back a trigger whose processes did not start. The caller already told its client
// that the workflow was accepted, so one slow moment of this node must not lose it.
func (a *WorkflowSupervisor) retryStart(id workflow.ID, trigger requeuedTrigger) {
	trigger.failedStarts++
	if trigger.failedStarts >= maxStartAttempts {
		a.Log().Error("giving up on workflow %s: its processes did not start in %d attempts", id, trigger.failedStarts)
		return
	}
	a.requeue(id, trigger)
}

func (a *WorkflowSupervisor) requeue(id workflow.ID, trigger requeuedTrigger) {
	if _, err := a.SendAfter(a.PID(), trigger, triggerRetryDelay); err != nil {
		a.Log().Error("failed to requeue trigger for workflow %s: %s", id, err)
		delete(a.queuedTriggers, id)
		return
	}
	a.queuedTriggers[id] = struct{}{}
}

// cancelAbsent cancels a workflow without an instance here. One that waits for a concurrency slot
// or a debounce gets an instance that ends at once, so the end is saved and announced like any other. The cancel
// of another one is left for the replica that runs it.
func (a *WorkflowSupervisor) cancelAbsent(msg messaging.CancelWorkflowMessage) {
	id := msg.WorkflowID
	waiting, err := a.slots.Leave(resolveNodeID(a.config), id.String())
	if err == nil && !waiting {
		waiting, err = a.debounces.Leave(resolveNodeID(a.config), id.String())
	}
	if err != nil {
		a.Log().Error("failed to take workflow %s out of the queue: %s", id, err)
		return
	}
	if !waiting {
		a.cancelElsewhere(msg)
		return
	}
	wf, err := a.workflowRepository.Get(id.String())
	if err != nil {
		a.Log().Error("failed to get workflow %s to cancel it: %s", id, err)
		return
	}
	if err := a.spawnWorkflowActor(wf.Graph().ID(), id, wf.Environment(), nil, true); err != nil {
		a.Log().Error("failed to cancel waiting workflow %s: %s", id, err)
		a.cancelElsewhere(msg) // it left the queue, so it is cancelled when it starts
	}
}

func (a *WorkflowSupervisor) spawnWorkflowActor(schemaID string, workflowID workflow.ID, environment string, input map[string]any, cancel bool) error {
	before := childPIDs(a.Children())
	err := a.StartChild(actornames.WorkflowInstanceSupervisor, workflowID, schemaID, environment, input, cancel)
	if err != nil {
		a.Log().Error("failed to spawn child for schema id %s : %s", schemaID, err)
		return err
	}

	// Every child of this supervisor has the same name, so the new one is told by its PID.
	for pid := range childPIDs(a.Children()) {
		if _, old := before[pid]; !old {
			a.workflowActors[workflowID] = pid
			a.Log().Debug("tracking workflow %s with pid %s", workflowID, pid)
			break
		}
	}
	return nil
}

func childPIDs(children []act.SupervisorChild) map[gen.PID]struct{} {
	pids := make(map[gen.PID]struct{}, len(children))
	for _, child := range children {
		pids[child.PID] = struct{}{}
	}
	return pids
}
