package actors

import (
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/concurrency"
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
	concurrencyMgr *concurrency.Manager,
) *WorkflowSupervisorFactory {
	return &WorkflowSupervisorFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowSupervisor{
				config:              cfg,
				workflowRepository:  workflowRepository,
				workflowInstanceSup: workflowInstanceSup,
				graphService:        graphService,
				concurrencyManager:  concurrencyMgr,
				workflowActors:      make(map[workflow.ID]gen.PID),
				releaseMap:          make(map[workflow.ID]func()),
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

	workflowActors map[workflow.ID]gen.PID
	releaseMap     map[workflow.ID]func()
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
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return nil
	}
	a.Log().Info("got message from %s - %s", from, msg.Type)
	a.Log().Debug("args: %s", msg.Args)

	switch msg.Type {
	case messaging.TriggerWorkflow:
		triggerMsg, err := msg.TriggerWorkflowMessage()
		if err != nil {
			a.Log().Error("failed to get trigger workflow message from message: %s", msg)
			return nil
		}

		// A trigger for a workflow this node already runs is a duplicate (for example a
		// redelivered queue message): starting it again would fail and must not take a slot.
		if a.isDuplicateTrigger(triggerMsg.WorkflowID) {
			a.Log().Info("workflow %s is already running here, dropping duplicate trigger", triggerMsg.WorkflowID)
			return nil
		}

		// Check workflow-level concurrency limit
		if graph, gErr := a.graphService.FindByID(triggerMsg.SchemaID); gErr == nil && graph.Schema().Concurrency != nil {
			release, ok := a.concurrencyManager.TryAcquireWorkflow(triggerMsg.SchemaID, graph.Schema().Concurrency.Limit)
			if !ok {
				a.Log().Info("concurrency limit reached for schema %s, requeueing trigger for workflow %s", triggerMsg.SchemaID, triggerMsg.WorkflowID)
				if _, retryErr := a.SendAfter(a.PID(), message, 500*time.Millisecond); retryErr != nil {
					a.Log().Error("failed to requeue trigger for workflow %s: %s", triggerMsg.WorkflowID, retryErr)
				}
				return nil
			}
			a.releaseMap[triggerMsg.WorkflowID] = release
		}

		err = a.spawnWorkflowActor(triggerMsg.SchemaID, triggerMsg.WorkflowID, triggerMsg.Environment, triggerMsg.Input)
		if err != nil {
			a.Log().Error("failed to spawn workflow actor for schema id %s : %s", triggerMsg.SchemaID, err)
			// Release concurrency slot on spawn failure
			if release, exists := a.releaseMap[triggerMsg.WorkflowID]; exists {
				release()
				delete(a.releaseMap, triggerMsg.WorkflowID)
			}
			return nil
		}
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
			a.Log().Warning("cancel requested for unknown/finished workflow %s: %s", cancelMsg.WorkflowID, sendErr)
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
			if spawnErr := a.spawnWorkflowActor(wf.Graph().ID(), retryMsg.WorkflowID, wf.Environment(), nil); spawnErr != nil {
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
		if spawnErr := a.spawnWorkflowActor(schemaID, wf.ID(), wf.Environment(), nil); spawnErr != nil {
			a.Log().Error("failed to recover workflow %s: %s", id, spawnErr)
		}
	}
}

// isDuplicateTrigger reports whether workflowID already has an instance or a concurrency
// slot on this node.
func (a *WorkflowSupervisor) isDuplicateTrigger(workflowID workflow.ID) bool {
	if _, running := a.workflowActors[workflowID]; running {
		return true
	}
	_, holdsSlot := a.releaseMap[workflowID]
	return holdsSlot
}

func (a *WorkflowSupervisor) spawnWorkflowActor(schemaID string, workflowID workflow.ID, environment string, input map[string]any) error {
	err := a.StartChild(actornames.WorkflowInstanceSupervisor, workflowID, schemaID, environment, input)
	if err != nil {
		a.Log().Error("failed to spawn child for schema id %s : %s", schemaID, err)
		return err
	}

	// Find the PID of the newly started child to track it for cleanup
	expectedName := gen.Atom(actornames.WorkflowInstanceSupervisorName(workflowID))
	for _, child := range a.Children() {
		if child.Name == expectedName {
			a.workflowActors[workflowID] = child.PID
			a.Log().Debug("tracking workflow %s with pid %s", workflowID, child.PID)
			break
		}
	}
	return nil
}
