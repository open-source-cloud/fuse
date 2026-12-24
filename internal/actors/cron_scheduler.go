package actors

import (
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

// cronTick is the message the scheduler sends itself when something may be due
type cronTick struct{}

// CronSchedulerFactory is a factory for creating CronScheduler actors
type CronSchedulerFactory ActorFactory[*CronScheduler]

// NewCronSchedulerFactory creates a new CronSchedulerFactory
func NewCronSchedulerFactory(
	cfg *config.Config,
	graphService services.GraphService,
	acceptor services.WorkflowAcceptor,
	schedules repositories.ScheduleRepository,
	idempotencyStore idempotency.Store,
	tracker *activity.Tracker,
) *CronSchedulerFactory {
	return &CronSchedulerFactory{
		Factory: func() gen.ProcessBehavior {
			engine := newCronEngine(cronEngineDeps{
				graphs:    graphService,
				acceptor:  acceptor,
				schedules: schedules,
				claims:    idempotencyStore,
				claimTTL:  cfg.Idempotency.CronTTL,
			})
			engine.skip = tracker.Skip
			return &CronScheduler{engine: engine}
		},
	}
}

// CronScheduler is the actor that drives the cron engine. Every replica runs one.
type CronScheduler struct {
	act.Actor
	engine *cronEngine
	cancel gen.CancelFunc // stops the pending tick
}

// Init starts what is due and schedules the next look
func (a *CronScheduler) Init(_ ...any) error {
	a.engine.log = a.Log()
	a.engine.send = func(msg messaging.Message) error {
		return a.Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
	}
	a.step(true)
	a.Log().Info("cron scheduler started with %d schedules", len(a.engine.entries))
	return nil
}

// HandleMessage does what is due, on its own ticks and when a schedule was changed
func (a *CronScheduler) HandleMessage(_ gen.PID, message any) error {
	switch msg := message.(type) {
	case cronTick:
		a.step(false)
	case messaging.Message:
		if msg.Type == messaging.ScheduleChanged {
			a.step(true)
		}
	}
	return nil
}

func (a *CronScheduler) step(changed bool) {
	if a.cancel != nil {
		a.cancel()
	}
	cancel, err := a.SendAfter(a.PID(), cronTick{}, max(a.engine.step(changed), time.Millisecond))
	if err != nil {
		a.Log().Error("failed to schedule the next cron check: %s", err)
	}
	a.cancel = cancel
}

// Terminate logs why the scheduler stopped
func (a *CronScheduler) Terminate(reason error) {
	a.Log().Info("cron scheduler terminated: %s", reason)
}
