package actors

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/pkg/workflow"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// WorkflowInstanceSupervisorFactory redefines a WorkflowInstanceSupervisor supervisor actor factory type for
//
//	better readability
type WorkflowInstanceSupervisorFactory ActorFactory[*WorkflowInstanceSupervisor]

// NewWorkflowInstanceSupervisorFactory creates a new dependency injection WorkflowInstanceSupervisor actor factory
func NewWorkflowInstanceSupervisorFactory(
	cfg *config.Config,
	workflowFuncPool *WorkflowFuncPoolFactory,
	workflowHandler *WorkflowHandlerFactory,
	workflowRepository repositories.WorkflowRepository,
) *WorkflowInstanceSupervisorFactory {
	return &WorkflowInstanceSupervisorFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowInstanceSupervisor{
				config:             cfg,
				workflowFuncPool:   workflowFuncPool,
				workflowHandler:    workflowHandler,
				workflowRepository: workflowRepository,
			}
		},
	}
}

type (
	// WorkflowInstanceSupervisor a WorkflowInstanceSupervisor supervisor actor
	WorkflowInstanceSupervisor struct {
		act.Supervisor

		config             *config.Config
		workflowFuncPool   *WorkflowFuncPoolFactory
		workflowHandler    *WorkflowHandlerFactory
		workflowRepository repositories.WorkflowRepository
	}
)

// Init invoked on a spawn Supervisor process. This is a mandatory callback for the implementation
func (a *WorkflowInstanceSupervisor) Init(args ...any) (act.SupervisorSpec, error) {
	if len(args) < 3 || len(args) > 6 {
		return act.SupervisorSpec{}, fmt.Errorf("workflow instance supervisor init args must be 3 == [workflowID, workflowSchemaID, environment]")
	}
	workflowID, ok := args[0].(workflow.ID)
	if !ok {
		return act.SupervisorSpec{}, fmt.Errorf("workflow instance supervisor init args must be 3 == [workflowID, workflowSchemaID, environment]; first arg must be a workflow.ID, got %T", args[0])
	}
	schemaID, ok := args[1].(string)
	if !ok {
		return act.SupervisorSpec{}, fmt.Errorf("workflow instance supervisor init args must be 3 == [workflowID, workflowSchemaID, environment]; second arg must be a string, got %T", args[1])
	}
	environment, ok := args[2].(string)
	if !ok {
		return act.SupervisorSpec{}, fmt.Errorf("workflow instance supervisor init args must be 3 == [workflowID, workflowSchemaID, environment]; third arg must be a string, got %T", args[2])
	}

	// The input is not logged: it can hold personal data. The execution trace has it.
	a.Log().Debug("starting process %s for workflow %s of schema %s", a.PID(), workflowID, schemaID)

	// An optional fourth arg carries the trigger input (nil on recovery and retry).
	var input map[string]any
	if len(args) >= 4 {
		input, _ = args[3].(map[string]any)
	}
	// An optional fifth arg asks to cancel the workflow instead of running it.
	cancel := false
	if len(args) >= 5 {
		cancel, _ = args[4].(bool)
	}
	// An optional sixth arg is told the PID. Nobody reads it anymore when ergo restarts the instance.
	if len(args) == 6 {
		if started, ok := args[5].(chan gen.PID); ok {
			select {
			case started <- a.PID():
			default:
			}
		}
	}

	handlerInitArgs := WorkflowHandlerInitArgs{
		schemaID:    schemaID,
		workflowID:  workflowID,
		environment: environment,
		input:       input,
		cancel:      cancel,
	}

	// supervisor specification
	spec := act.SupervisorSpec{
		Type: act.SupervisorTypeOneForOne,
		// children
		Children: []act.SupervisorChildSpec{
			{
				Name:    gen.Atom(WorkflowFuncPoolName(workflowID)),
				Factory: a.workflowFuncPool.Factory,
				Args:    []any{},
			},
			{
				Name:    gen.Atom(actornames.WorkflowHandlerName(workflowID)),
				Factory: a.workflowHandler.Factory,
				Args:    []any{handlerInitArgs},
			},
		},
		// strategy
		Restart: act.SupervisorRestart{
			Strategy:  act.SupervisorStrategyPermanent,
			Intensity: 2, // How big bursts of restarts you want to tolerate.
			Period:    5, // In seconds.
		},
	}

	return spec, nil
}

// HandleMessage invoked if Supervisor received a message sent with gen.Process.Send(...).
// Non-nil value of the returning error will cause termination of this process.
// To stop this process normally, return gen.TerminateReasonNormal or
// gen.TerminateReasonShutdown. Any other - for abnormal termination.
func (a *WorkflowInstanceSupervisor) HandleMessage(from gen.PID, message any) error {
	msg, ok := message.(messaging.Message)
	if !ok {
		a.Log().Error("message from %s is not a messaging.Message", from)
		return fmt.Errorf("message from %s is not a messaging.Message", from)
	}
	a.Log().Debug("got message from %s - %s", from, msg.Type)

	if msg.Type == messaging.WorkflowCompleted {
		a.Log().Debug("workflow completed, shutting down actor tree")
		return gen.TerminateReasonNormal
	}

	return nil
}

// Terminate invoked on a termination process
func (a *WorkflowInstanceSupervisor) Terminate(reason error) {
	a.Log().Debug("process terminated with reason: %s", reason)
}

// HandleInspect invoked on the request made with gen.Process.Inspect(...)
func (a *WorkflowInstanceSupervisor) HandleInspect(from gen.PID, _ ...string) map[string]string {
	a.Log().Debug("process got inspect request from %s", from)
	return nil
}

// HandleEvent handles events in the context of a WorkflowInstanceSupervisor
func (a *WorkflowInstanceSupervisor) HandleEvent(event gen.MessageEvent) error {
	a.Log().Debug("received event %s", event.Event)
	return nil
}
