package actors

import (
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// WorkflowClaimActorFactory builds the HA workflow claim actor.
type WorkflowClaimActorFactory ActorFactory[*WorkflowClaimActor]

// NewWorkflowClaimActorFactory constructs the factory.
func NewWorkflowClaimActorFactory(
	cfg *config.Config,
	claimRepo repositories.ClaimRepository,
	tracker *activity.Tracker,
) *WorkflowClaimActorFactory {
	return &WorkflowClaimActorFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowClaimActor{
				config:    cfg,
				claimRepo: claimRepo,
				tracker:   tracker,
				warned:    make(map[string]struct{}),
			}
		},
	}
}

// minGoneNodeAge is the least time without a heartbeat before a node record is deleted.
const minGoneNodeAge = 10 * time.Minute

// claimTickMsg is the periodic sweep tick message.
type claimTickMsg struct{}

// ClaimSweepNowMsg requests an immediate claim sweep (sent by PgListenerActor on NOTIFY).
type ClaimSweepNowMsg struct{}

// WorkflowClaimActor periodically claims unclaimed workflows and maintains heartbeats.
type WorkflowClaimActor struct {
	act.Actor

	config    *config.Config
	claimRepo repositories.ClaimRepository
	tracker   *activity.Tracker

	tickCancel gen.CancelFunc
	lastRound  time.Time
	// warned holds the stale nodes already logged, so each one is reported once
	warned map[string]struct{}
}

// Init starts the periodic claim sweep timer.
func (a *WorkflowClaimActor) Init(_ ...any) error {
	a.Log().Info("starting workflow claim actor (node: %s, sweep: %s)",
		a.config.HA.NodeID, a.config.HA.ClaimSweepInterval)

	cancel, err := a.SendAfter(a.PID(), claimTickMsg{}, a.config.HA.ClaimSweepInterval)
	if err != nil {
		return fmt.Errorf("failed to schedule claim tick: %w", err)
	}
	a.tickCancel = cancel

	// Initial heartbeat
	a.heartbeat()

	return nil
}

// HandleMessage processes tick messages.
func (a *WorkflowClaimActor) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case claimTickMsg:
		if !a.tracker.Skip(a.lastRound) {
			a.round()
		}

		// Reschedule the next tick
		cancel, err := a.SendAfter(a.PID(), claimTickMsg{}, a.config.HA.ClaimSweepInterval)
		if err != nil {
			a.Log().Error("failed to reschedule claim tick: %s", err)
		} else {
			a.tickCancel = cancel
		}
	case ClaimSweepNowMsg:
		// Fast path: PG LISTEN/NOTIFY triggered an immediate sweep
		a.sweep()
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

// Terminate is called on actor shutdown. The workflows are released by the application's stop hook,
// because ergo does not wait for this callback before the process ends.
func (a *WorkflowClaimActor) Terminate(reason error) {
	a.Log().Info("workflow claim actor terminating: %s", reason)

	if a.tickCancel != nil {
		a.tickCancel()
	}
}

// round does the periodic work, then decides whether the engine can stop doing it for a while.
func (a *WorkflowClaimActor) round() {
	a.lastRound = time.Now()
	a.sweep()
	if a.tracker.HeartbeatOlderThan(a.heartbeatInterval()) {
		a.heartbeat()
	}
	a.detectStaleNodes()
	a.updateIdle()
}

// heartbeatInterval keeps at least two heartbeats inside a lease, whatever the configuration says.
// Half a sweep is taken off because rounds are the only time to send one.
func (a *WorkflowClaimActor) heartbeatInterval() time.Duration {
	return min(a.config.HA.HeartbeatInterval, a.config.HA.LeaseTimeout/3) - a.config.HA.ClaimSweepInterval/2
}

func (a *WorkflowClaimActor) updateIdle() {
	if !a.tracker.Quiet() {
		return
	}
	canIdle, err := a.claimRepo.CanIdle(a.nodeID())
	if err != nil {
		a.Log().Error("idle check failed: %s", err)
		canIdle = false
	}
	if !a.tracker.SetIdle(canIdle) {
		return
	}
	if canIdle {
		a.Log().Info("engine is idle: next look at the database in %s, or when work arrives", a.config.Idle.CheckInterval)
	} else {
		a.Log().Info("engine is no longer idle: another node or an open workflow showed up")
	}
}

func (a *WorkflowClaimActor) sweep() {
	nodeID := a.nodeID()
	claimed, err := a.claimRepo.ClaimWorkflows(nodeID, 10)
	if err != nil {
		a.Log().Error("claim sweep failed: %s", err)
		return
	}
	if len(claimed) == 0 {
		return
	}

	a.Log().Info("claimed %d workflow(s)", len(claimed))
	for _, cw := range claimed {
		triggerMsg := messaging.NewTriggerWorkflowMessage(cw.SchemaID, workflow.ID(cw.WorkflowID))
		if sendErr := a.Send(gen.Atom(actornames.WorkflowSupervisorName), triggerMsg); sendErr != nil {
			a.Log().Error("failed to send trigger for claimed workflow %s: %s", cw.WorkflowID, sendErr)
		}
	}
}

func (a *WorkflowClaimActor) heartbeat() {
	nodeID := a.nodeID()
	host, port := heartbeatAddress(a.config)
	if err := a.claimRepo.Heartbeat(nodeID, host, port); err != nil {
		a.Log().Error("heartbeat failed: %s", err)
		return
	}
	a.tracker.HeartbeatSent()
}

func (a *WorkflowClaimActor) detectStaleNodes() {
	stale, err := a.claimRepo.FindStaleNodes(a.config.HA.LeaseTimeout)
	if err != nil {
		a.Log().Error("stale node detection failed: %s", err)
		return
	}
	a.warnStaleNodes(stale)
	if len(stale) == 0 {
		return
	}

	released, reassignErr := a.claimRepo.ReassignFromStaleNodes(stale)
	if reassignErr != nil {
		a.Log().Error("failed to reassign from stale nodes: %s", reassignErr)
		return
	}
	if released > 0 {
		a.Log().Info("released %d workflow(s) from stale nodes", released)
	}
	a.removeGoneNodes()
}

func (a *WorkflowClaimActor) warnStaleNodes(stale []string) {
	current := make(map[string]struct{}, len(stale))
	var fresh []string
	for _, id := range stale {
		current[id] = struct{}{}
		if _, known := a.warned[id]; !known {
			fresh = append(fresh, id)
		}
	}
	a.warned = current
	if len(fresh) > 0 {
		a.Log().Warning("detected %d stale node(s): %v", len(fresh), fresh)
	}
}

// removeGoneNodes forgets nodes that stopped long ago without a clean shutdown. An idle node still
// sends a heartbeat on each idle check, so two missed ones mean it is gone.
func (a *WorkflowClaimActor) removeGoneNodes() {
	gone, err := a.claimRepo.FindStaleNodes(max(2*a.config.Idle.CheckInterval, minGoneNodeAge))
	if err != nil {
		a.Log().Error("failed to find gone nodes: %s", err)
		return
	}
	if len(gone) == 0 {
		return
	}
	if err := a.claimRepo.RemoveNodes(gone); err != nil {
		a.Log().Error("failed to remove gone nodes: %s", err)
		return
	}
	a.Log().Info("removed %d node(s) that are gone: %v", len(gone), gone)
}

func (a *WorkflowClaimActor) nodeID() string {
	return a.config.HA.EffectiveNodeID()
}
