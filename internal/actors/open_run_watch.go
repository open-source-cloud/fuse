package actors

import (
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// OpenRunWatchFactory is the factory for the OpenRunWatch.
type OpenRunWatchFactory ActorFactory[*OpenRunWatch]

// NewOpenRunWatchFactory creates the factory.
func NewOpenRunWatchFactory(cfg *config.Config, claims repositories.ClaimRepository, workflows repositories.WorkflowRepository, tracker *activity.Tracker) *OpenRunWatchFactory {
	return &OpenRunWatchFactory{
		Factory: func() gen.ProcessBehavior {
			return &OpenRunWatch{config: cfg, claims: claims, workflows: workflows, tracker: tracker}
		},
	}
}

type (
	openRunWatchMsg struct{}

	// openRunsMsg tells the WorkflowSupervisor which workflows this node has to run.
	openRunsMsg struct{ ids []string }
)

// OpenRunWatch lists the open workflows of this node for the WorkflowSupervisor, which starts those
// that nothing runs (ADR-0105). It is a process of its own, so that a database that does not answer
// holds nothing else.
type OpenRunWatch struct {
	act.Actor

	config    *config.Config
	claims    repositories.ClaimRepository
	workflows repositories.WorkflowRepository
	tracker   *activity.Tracker
	lastLook  time.Time
}

// Init schedules the first look.
func (a *OpenRunWatch) Init(_ ...any) error {
	if err := a.schedule(); err != nil {
		return fmt.Errorf("failed to schedule the watch of open workflows: %w", err)
	}
	return nil
}

// The supervisor acts after the second look, so a workflow is started again within one lease.
func (a *OpenRunWatch) schedule() error {
	_, err := a.SendAfter(a.PID(), openRunWatchMsg{}, max(a.config.HA.LeaseTimeout/2, time.Second))
	return err
}

// HandleMessage looks once and schedules the next look.
func (a *OpenRunWatch) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(openRunWatchMsg); !ok {
		a.Log().Warning("unknown message type: %T", message)
		return nil
	}
	if !a.tracker.Skip(a.lastLook) {
		a.look()
	}
	if err := a.schedule(); err != nil {
		a.Log().Error("failed to reschedule the watch of open workflows: %s", err)
	}
	return nil
}

func (a *OpenRunWatch) look() {
	a.lastLook = time.Now()
	ids, err := a.openRuns()
	if err != nil {
		a.Log().Error("failed to list the open workflows of this node: %s", err)
		return
	}
	if err := a.Send(gen.Atom(actornames.WorkflowSupervisorName), openRunsMsg{ids: ids}); err != nil {
		a.Log().Error("failed to tell the open workflows of this node: %s", err)
	}
}

func (a *OpenRunWatch) openRuns() ([]string, error) {
	if a.config.HA.Enabled {
		return a.claims.OpenWorkflows(a.config.HA.EffectiveNodeID())
	}
	return a.workflows.FindByState(internalworkflow.StateRunning, internalworkflow.StateSleeping)
}
