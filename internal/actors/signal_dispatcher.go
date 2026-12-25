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
	"github.com/open-source-cloud/fuse/internal/signals"
)

// signalBatchSize bounds how many signals one poll delivers.
const signalBatchSize = 100

// dropEndedEvery is how many polls pass between sweeps of signals for ended workflows.
const dropEndedEvery = 30

// SignalDispatcherActorFactory is the factory for the SignalDispatcherActor.
type SignalDispatcherActorFactory ActorFactory[*SignalDispatcherActor]

// NewSignalDispatcherActorFactory creates the factory. Without a signal store (memory
// driver) the factory is empty and the actor is not started.
func NewSignalDispatcherActorFactory(cfg *config.Config, store repositories.SignalRepository, tracker *activity.Tracker) *SignalDispatcherActorFactory {
	if store == nil {
		return &SignalDispatcherActorFactory{}
	}
	return &SignalDispatcherActorFactory{
		Factory: func() gen.ProcessBehavior {
			return &SignalDispatcherActor{config: cfg, store: store, tracker: tracker}
		},
	}
}

type signalPollMsg struct{}

// signalPollNowMsg asks for a poll before the next one is due.
type signalPollNowMsg struct{}

// SignalDispatcherActor delivers stored signals (async results, resolved awakeables) to the
// workflows that run on this replica (#103). A signal whose workflow actor is not here is
// released for the replica that runs it.
type SignalDispatcherActor struct {
	act.Actor

	config  *config.Config
	store   repositories.SignalRepository
	tracker *activity.Tracker
	polls   int
	// lastPoll is when an idle engine last looked for the cancel of a workflow that cannot start.
	lastPoll time.Time
}

// Init schedules the first poll.
func (a *SignalDispatcherActor) Init(_ ...any) error {
	a.Log().Info("starting signal dispatcher (poll: %s)", a.pollInterval())
	if _, err := a.SendAfter(a.PID(), signalPollMsg{}, a.pollInterval()); err != nil {
		return fmt.Errorf("failed to schedule signal poll: %w", err)
	}
	return nil
}

// HandleMessage delivers pending signals and schedules the next poll.
func (a *SignalDispatcherActor) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case signalPollMsg, signalPollNowMsg:
	default:
		a.Log().Warning("unknown message type: %T", message)
		return nil
	}
	// Signals are only delivered to workflows that run here, and a cancel also to one that cannot start.
	if a.tracker.Running() > 0 || (a.tracker.HasUnreadable() && !a.tracker.Skip(a.lastPoll)) {
		a.lastPoll = time.Now()
		a.poll()
	}
	if _, now := message.(signalPollNowMsg); now {
		return nil
	}
	if _, err := a.SendAfter(a.PID(), signalPollMsg{}, a.pollInterval()); err != nil {
		a.Log().Error("failed to reschedule signal poll: %s", err)
	}
	return nil
}

func (a *SignalDispatcherActor) poll() {
	a.polls++
	if a.polls%dropEndedEvery == 0 {
		if dropped, err := a.store.DropForEndedWorkflows(); err != nil {
			a.Log().Error("failed to drop signals of ended workflows: %s", err)
		} else if dropped > 0 {
			a.Log().Info("dropped %d signal(s) of ended workflows", dropped)
		}
	}

	pending, err := a.store.ClaimPending(a.ownerFilter(), signalBatchSize)
	if err != nil {
		a.Log().Error("failed to claim pending signals: %s", err)
		return
	}
	for _, sig := range pending {
		msg, msgErr := sig.Message()
		if msgErr != nil {
			a.Log().Error("dropping unreadable signal %s: %s", sig.Key, msgErr)
			continue
		}
		sendErr := a.Send(gen.Atom(actornames.WorkflowHandlerName(sig.WorkflowID)), msg)
		if sendErr != nil && sig.Kind == signals.KindCancel && a.tracker.Unreadable(sig.WorkflowID.String()) {
			sendErr = a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
		}
		if sendErr != nil {
			// Not running here (yet): put it back for the next poll or another replica.
			if releaseErr := a.store.Release(sig.ID); releaseErr != nil {
				a.Log().Error("failed to release signal %s: %s", sig.Key, releaseErr)
			}
			continue
		}
		a.Log().Debug("delivered signal %s to workflow %s", sig.Key, sig.WorkflowID)
	}
}

// ownerFilter limits polling to workflows this node owns when HA claims are on. Without
// HA every replica polls every signal and delivers the ones whose workflow runs locally.
func (a *SignalDispatcherActor) ownerFilter() string {
	if !a.config.HA.Enabled {
		return ""
	}
	return resolveNodeID(a.config)
}

func (a *SignalDispatcherActor) pollInterval() time.Duration {
	if a.config.Signals.PollInterval <= 0 {
		return time.Second
	}
	return a.config.Signals.PollInterval
}
