package actors

import (
	"errors"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/concurrency"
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
	concurrencyMgr *concurrency.Manager,
	signalStore repositories.SignalRepository,
	journalRepository repositories.JournalRepository,
) *WorkflowSupervisorFactory {
	return &WorkflowSupervisorFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowSupervisor{
				config:              cfg,
				workflowRepository:  workflowRepository,
				workflowInstanceSup: workflowInstanceSup,
				graphService:        graphService,
				concurrencyManager:  concurrencyMgr,
				signalStore:         signalStore,
				journalRepository:   journalRepository,
				workflowActors:      make(map[workflow.ID]gen.PID),
				releaseMap:          make(map[workflow.ID]func()),
				queuedTriggers:      make(map[workflow.ID]struct{}),
				cancelledTriggers:   make(map[workflow.ID]struct{}),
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
	concurrencyManager  *concurrency.Manager
	signalStore         repositories.SignalRepository // nil with the memory driver
	journalRepository   repositories.JournalRepository

	workflowActors map[workflow.ID]gen.PID
	releaseMap     map[workflow.ID]func()
	// queuedTriggers are triggers waiting for a concurrency slot or for another try, by workflow id
	queuedTriggers map[workflow.ID]struct{}
	// cancelledTriggers are the queued triggers whose workflow was cancelled while it waited
	cancelledTriggers map[workflow.ID]struct{}
}

// triggerRetryDelay is the pause before a trigger that could not start is tried again.
const triggerRetryDelay = 500 * time.Millisecond

// maxStartAttempts bounds the tries to start one workflow. A failed one can take 5 seconds, the
// time ergo gives a process to initialize.
const maxStartAttempts = 20

// requeuedTrigger is a trigger the supervisor sent to itself to retry once a concurrency slot
// may be free, or after its processes could not start. It is told apart from a new trigger for the
// same workflow, which is dropped.
type requeuedTrigger struct {
	message messaging.Message
	slotKey string
	// failedStarts counts the tries in which the processes of the workflow did not start.
	failedStarts int
}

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
	if rq, requeued := message.(requeuedTrigger); requeued {
		a.handleTrigger(rq.message, &rq)
		return nil
	}
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return nil
	}
	a.Log().Info("got message from %s - %s", from, msg.Type)
	a.Log().Debug("args: %s", msg.Args)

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
		if _, queued := a.queuedTriggers[cancelMsg.WorkflowID]; queued {
			// Its next try ends it, without waiting for a slot.
			a.cancelledTriggers[cancelMsg.WorkflowID] = struct{}{}
			return nil
		}
		handlerName := actornames.WorkflowHandlerName(cancelMsg.WorkflowID)
		if sendErr := a.Send(gen.Atom(handlerName), message); sendErr != nil {
			a.cancelElsewhere(cancelMsg)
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
	a.Log().Info("process got inspect request from %s", from)
	return nil
}

// HandleChildStart invoked when a child process starts successfully
func (a *WorkflowSupervisor) HandleChildStart(name gen.Atom, pid gen.PID) error {
	a.Log().Info("child started: %s (pid: %s)", name, pid)
	return nil
}

// HandleChildTerminate invoked when a child process terminates.
// Cleans up the workflowActors map to free resources for completed workflows.
func (a *WorkflowSupervisor) HandleChildTerminate(name gen.Atom, pid gen.PID, reason error) error {
	a.Log().Info("child terminated: %s (pid: %s, reason: %s)", name, pid, reason)
	for wfID, wfPID := range a.workflowActors {
		if wfPID == pid {
			delete(a.workflowActors, wfID)
			// Release concurrency slot if one was acquired
			if release, exists := a.releaseMap[wfID]; exists {
				release()
				delete(a.releaseMap, wfID)
			}
			a.Log().Info("cleaned up workflow actor for workflow %s", wfID)
			break
		}
	}
	return nil
}

// HandleEvent handles events within a WorkflowSupervisor supervisor actor context
func (a *WorkflowSupervisor) HandleEvent(event gen.MessageEvent) error {
	a.Log().Info("received event %s with value: %#v", event.Event, event.Message)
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
		wf, getErr := a.workflowRepository.Get(id)
		if getErr != nil {
			a.Log().Error("failed to get workflow %s for recovery: %s", id, getErr)
			continue
		}
		schemaID := wf.Schema().ID
		if wf.State() == internalworkflow.StateUntriggered {
			// It never started, so it goes through the concurrency limit as a new trigger does.
			a.handleTrigger(messaging.NewTriggerWorkflowMessage(schemaID, wf.ID()), nil)
			continue
		}
		if spawnErr := a.spawnWorkflowActor(schemaID, wf.ID(), wf.Environment(), nil, false); spawnErr != nil {
			a.Log().Error("failed to recover workflow %s: %s", id, spawnErr)
			a.retryStart(wf.ID(), requeuedTrigger{message: messaging.NewTriggerWorkflowMessage(schemaID, wf.ID())})
		}
	}
}

// handleTrigger starts the workflow of a trigger message, or requeues it while the schema's
// concurrency limit is full. A new trigger for a workflow that already runs here, holds a slot
// or waits in the requeue loop is a duplicate (for example a redelivered queue message) and is
// dropped, so it can neither take a second slot nor start the workflow twice. waiting is set when
// msg comes from the requeue loop, and carries the concurrency key found the first time.
func (a *WorkflowSupervisor) handleTrigger(msg messaging.Message, waiting *requeuedTrigger) {
	requeued := waiting != nil
	triggerMsg, err := msg.TriggerWorkflowMessage()
	if err != nil {
		a.Log().Error("failed to get trigger workflow message from message: %s", msg)
		return
	}
	id := triggerMsg.WorkflowID
	if requeued {
		// This is the waiting trigger itself: it is put back below if it has to wait again.
		delete(a.queuedTriggers, id)
	}
	if reason := a.duplicateReason(id, requeued); reason != "" {
		a.Log().Info("dropping duplicate trigger for workflow %s: %s", id, reason)
		return
	}

	graph, gErr := a.graphService.FindByID(triggerMsg.SchemaID)
	if errors.Is(gErr, repositories.ErrGraphNotFound) {
		// Spawning would only fail in the handler's Init and restart the instance.
		a.Log().Error("dropping trigger for workflow %s: schema %s not found", id, triggerMsg.SchemaID)
		delete(a.queuedTriggers, id)
		delete(a.cancelledTriggers, id)
		return
	}

	next := requeuedTrigger{message: msg}
	if waiting != nil {
		next = *waiting
	}

	// Check workflow-level concurrency limit. A cancelled workflow only has its end saved.
	_, cancelled := a.cancelledTriggers[id]
	if !cancelled && gErr == nil && graph.Schema().Concurrency != nil {
		next.slotKey = a.slotKey(graph.Schema().Concurrency.Key, triggerMsg, waiting)
		release, ok := a.concurrencyManager.TryAcquireWorkflow(triggerMsg.SchemaID, next.slotKey, graph.Schema().Concurrency.Limit)
		if !ok {
			a.Log().Info("concurrency limit reached for schema %s, requeueing trigger for workflow %s", triggerMsg.SchemaID, id)
			a.requeue(id, next)
			return
		}
		a.releaseMap[id] = release
	}
	delete(a.queuedTriggers, id)

	if err := a.spawnWorkflowActor(triggerMsg.SchemaID, id, triggerMsg.Environment, triggerMsg.Input, cancelled); err != nil {
		a.Log().Error("failed to spawn workflow actor for schema id %s : %s", triggerMsg.SchemaID, err)
		// Release concurrency slot on spawn failure
		if release, exists := a.releaseMap[id]; exists {
			release()
			delete(a.releaseMap, id)
		}
		a.retryStart(id, next)
		return
	}
	delete(a.cancelledTriggers, id)
}

// retryStart puts back a trigger whose processes did not start. The caller already told its client
// that the workflow was accepted, so one slow moment of this node must not lose it.
func (a *WorkflowSupervisor) retryStart(id workflow.ID, trigger requeuedTrigger) {
	trigger.failedStarts++
	if trigger.failedStarts >= maxStartAttempts {
		a.Log().Error("giving up on workflow %s: its processes did not start in %d attempts", id, trigger.failedStarts)
		delete(a.cancelledTriggers, id)
		return
	}
	a.requeue(id, trigger)
}

func (a *WorkflowSupervisor) requeue(id workflow.ID, trigger requeuedTrigger) {
	if _, err := a.SendAfter(a.PID(), trigger, triggerRetryDelay); err != nil {
		a.Log().Error("failed to requeue trigger for workflow %s: %s", id, err)
		delete(a.queuedTriggers, id)
		delete(a.cancelledTriggers, id)
		return
	}
	a.queuedTriggers[id] = struct{}{}
}

// slotKey returns the value of the concurrency key for a trigger. A key that cannot be read puts
// the workflow in the group without a key, so it still counts against a limit.
func (a *WorkflowSupervisor) slotKey(expression string, trigger messaging.TriggerWorkflowMessage, waiting *requeuedTrigger) string {
	if waiting != nil {
		return waiting.slotKey
	}
	input := trigger.Input
	if input == nil && expression != "" {
		// The recovery and the claim sweep know only the id of the workflow.
		entries, err := a.journalRepository.LoadAll(trigger.WorkflowID.String())
		if err != nil {
			a.Log().Warning("failed to read the input of workflow %s: %s", trigger.WorkflowID, err)
		}
		input, _ = internalworkflow.AcceptedInput(entries)
	}
	key, err := internalworkflow.ConcurrencyKey(expression, input)
	if err != nil {
		a.Log().Warning("workflow %s shares the concurrency limit of runs without a key: %s", trigger.WorkflowID, err)
	}
	return key
}

// duplicateReason says why a trigger for workflowID must be dropped, or returns "" when it
// may start. A requeued trigger is the one waiting for a slot, so only a new trigger is
// dropped for being queued.
func (a *WorkflowSupervisor) duplicateReason(workflowID workflow.ID, requeued bool) string {
	if _, running := a.workflowActors[workflowID]; running {
		return "it already runs here"
	}
	if _, holdsSlot := a.releaseMap[workflowID]; holdsSlot {
		return "it already holds a concurrency slot"
	}
	if _, queued := a.queuedTriggers[workflowID]; queued && !requeued {
		return "it is already waiting for a concurrency slot"
	}
	return ""
}

// spawnWorkflowActor starts the processes of a workflow. With cancelled, a workflow that did not
// start yet ends as cancelled instead of running.
func (a *WorkflowSupervisor) spawnWorkflowActor(schemaID string, workflowID workflow.ID, environment string, input map[string]any, cancelled bool) error {
	before := childPIDs(a.Children())
	err := a.StartChild(actornames.WorkflowInstanceSupervisor, workflowID, schemaID, environment, input, cancelled)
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
