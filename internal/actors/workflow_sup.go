package actors

import (
	"errors"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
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
	tracker *activity.Tracker,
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
				tracker:             tracker,
				workflowActors:      make(map[workflow.ID]gen.PID),
				workflowsByPID:      make(map[gen.PID]workflow.ID),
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
	tracker             *activity.Tracker

	workflowActors map[workflow.ID]gen.PID
	workflowsByPID map[gen.PID]workflow.ID // the same pairs, to find the workflow of a child that ended
	// queuedTriggers are triggers waiting for another try, by workflow id
	queuedTriggers map[workflow.ID]struct{}
	// absent are the open workflows of this node that had no instance here at the last look.
	absent map[workflow.ID]struct{}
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
	cancel     bool   // end it instead: a later event took its place (ADR-0094)
	failure    string // end it in error instead, for this reason
	attempt    int
}

// requestForStopping is a cancel or a retry that came while the instance of its workflow was stopping.
type requestForStopping struct {
	message messaging.Message
	attempt int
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
	if open, ok := message.(openRunsMsg); ok {
		a.startAbsent(open.ids)
		return nil
	}
	if rq, requeued := message.(requeuedTrigger); requeued {
		a.handleTrigger(rq.message, &rq)
		return nil
	}
	attempt := 0
	if again, ok := message.(requestForStopping); ok {
		message, attempt = again.message, again.attempt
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
		if sendErr := a.Send(gen.Atom(handlerName), message); sendErr != nil && !a.waitForStop(cancelMsg.WorkflowID, msg, attempt) {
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
		if sendErr := a.Send(gen.Atom(handlerName), message); sendErr != nil && !a.waitForStop(retryMsg.WorkflowID, msg, attempt) {
			a.Log().Info("respawning workflow actor for retry of %s", retryMsg.WorkflowID)
			wf, getErr := a.workflowRepository.Get(retryMsg.WorkflowID.String())
			if getErr != nil {
				a.Log().Error("failed to get workflow %s for retry: %s", retryMsg.WorkflowID, getErr)
				return nil
			}
			if spawnErr := a.spawnWorkflowActor(startArgs{schemaID: wf.Graph().ID(), workflowID: retryMsg.WorkflowID, environment: wf.Environment()}); spawnErr != nil {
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
	if wfID, tracked := a.workflowsByPID[pid]; tracked {
		delete(a.workflowsByPID, pid)
		delete(a.workflowActors, wfID)
		a.Log().Debug("cleaned up workflow actor for workflow %s", wfID)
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
		a.recoverWorkflow(id)
	}
}

func (a *WorkflowSupervisor) recoverWorkflow(id string) {
	wf, err := a.workflowRepository.Get(id)
	if err != nil {
		a.Log().Error("failed to get workflow %s for recovery: %s", id, err)
		return
	}
	schemaID := wf.Schema().ID
	switch {
	case wf.State().IsTerminal():
		return
	case wf.State() == internalworkflow.StateUntriggered:
		// It never started, so it starts as a new trigger does.
		a.handleTrigger(messaging.NewTriggerWorkflowMessage(schemaID, wf.ID()), nil)
		return
	}
	if err := a.spawnWorkflowActor(startArgs{schemaID: schemaID, workflowID: wf.ID(), environment: wf.Environment()}); err != nil {
		a.Log().Error("failed to recover workflow %s: %s", id, err)
		a.retryStart(wf.ID(), requeuedTrigger{message: messaging.NewTriggerWorkflowMessage(schemaID, wf.ID())})
	}
}

// startAbsent starts the open workflows of this node that have no instance here, as after the database
// was away when one had to be loaded. Nothing else would go on with them before a restart. It waits for a
// second look, because one can start or end while the first is made.
func (a *WorkflowSupervisor) startAbsent(open []string) {
	before := a.absent
	a.absent = make(map[workflow.ID]struct{})
	for _, id := range open {
		wfID := workflow.ID(id)
		_, running := a.workflowActors[wfID]
		_, queued := a.queuedTriggers[wfID]
		if running || queued || a.tracker.Unreadable(id) {
			continue
		}
		if _, again := before[wfID]; !again {
			a.absent[wfID] = struct{}{}
			continue
		}
		a.Log().Warning("workflow %s is open and nothing runs it: starting it again", id)
		a.recoverWorkflow(id)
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
	// A workflow that is saved already goes on, also when its schema was deleted since. Whoever sends a
	// trigger for a new one checks that the schema is turned on.
	if _, gErr := a.graphService.FindByID(triggerMsg.SchemaID); errors.Is(gErr, repositories.ErrGraphNotFound) &&
		!a.workflowRepository.Exists(id.String()) {
		a.Log().Error("dropping trigger for workflow %s: schema %s not found", id, triggerMsg.SchemaID)
		return
	}

	if err := a.spawnWorkflowActor(startArgs{schemaID: triggerMsg.SchemaID, workflowID: id, environment: triggerMsg.Environment, input: triggerMsg.Input}); err != nil {
		a.Log().Error("failed to spawn workflow actor for schema id %s : %s", triggerMsg.SchemaID, err)
		a.retryStart(id, next)
	}
}

// startAdmitted starts a workflow that got its slot, once the instance that put it in the queue is
// gone.
func (a *WorkflowSupervisor) startAdmitted(msg admittedWorkflow) {
	if _, stopping := a.workflowActors[msg.workflowID]; !stopping {
		// The workflow is saved, so its environment and input come from there.
		if err := a.spawnWorkflowActor(startArgs{schemaID: msg.schemaID, workflowID: msg.workflowID, cancel: msg.cancel, failure: msg.failure}); err != nil {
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

// waitForStop reports whether a request has to wait because the instance of its workflow is stopping.
// Another instance cannot start before that one is gone.
func (a *WorkflowSupervisor) waitForStop(id workflow.ID, msg messaging.Message, attempt int) bool {
	if _, stopping := a.workflowActors[id]; !stopping || attempt >= admittedMaxAttempts {
		return false
	}
	if _, err := a.SendAfter(a.PID(), requestForStopping{message: msg, attempt: attempt + 1}, admittedRetryDelay); err != nil {
		a.Log().Error("failed to keep the %s of workflow %s: %s", msg.Type, id, err)
		return false
	}
	return true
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
// or a debounce, or whose history is gone, gets an instance that ends at once, so the end is saved and
// announced like any other. The cancel of another one is left for the replica that runs it.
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
	_, starting := a.workflowActors[id]
	if !waiting && (starting || !a.tracker.Unreadable(id.String())) {
		cancelElsewhere(a, a.workflowRepository, a.signalStore, msg)
		return
	}
	wf, err := a.workflowRepository.Get(id.String())
	if err != nil {
		a.Log().Error("failed to get workflow %s to cancel it: %s", id, err)
		return
	}
	if err := a.spawnWorkflowActor(startArgs{schemaID: wf.Graph().ID(), workflowID: id, environment: wf.Environment(), cancel: true}); err != nil {
		a.Log().Error("failed to cancel workflow %s: %s", id, err)
		cancelElsewhere(a, a.workflowRepository, a.signalStore, msg) // it left the queue, so it is cancelled when it starts
	}
}

// startArgs says which workflow an instance is for and what it does with it.
type startArgs = WorkflowHandlerInitArgs

func (a *WorkflowSupervisor) spawnWorkflowActor(args startArgs) error {
	schemaID, workflowID := args.schemaID, args.workflowID
	// The instance tells its PID while StartChild waits for it. Listing the children to find the new one
	// takes longer the more workflows are open.
	started := make(chan gen.PID, 1)
	err := a.StartChild(actornames.WorkflowInstanceSupervisor, args, started)
	if err != nil {
		a.Log().Error("failed to spawn child for schema id %s : %s", schemaID, err)
		return err
	}
	select {
	case pid := <-started:
		a.workflowActors[workflowID] = pid
		a.workflowsByPID[pid] = workflowID
		a.Log().Debug("tracking workflow %s with pid %s", workflowID, pid)
	default:
		a.Log().Error("the instance of workflow %s did not tell its PID", workflowID)
	}
	return nil
}
