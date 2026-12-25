package actors

import (
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/services"
)

// PackageSyncFactory is the factory for the PackageSync actor.
type PackageSyncFactory ActorFactory[*PackageSync]

// NewPackageSyncFactory creates the factory.
func NewPackageSyncFactory(cfg *config.Config, packageService services.PackageService, tracker *activity.Tracker) *PackageSyncFactory {
	return &PackageSyncFactory{
		Factory: func() gen.ProcessBehavior {
			return &PackageSync{interval: cfg.HA.ClaimSweepInterval, packageService: packageService, tracker: tracker}
		},
	}
}

type packageSyncTick struct{}

// packageSyncNowMsg says that another node saved a package.
type packageSyncNowMsg struct{}

// PackageSync keeps the packages registered here in step with the ones other replicas save.
type PackageSync struct {
	act.Actor

	interval       time.Duration
	packageService services.PackageService
	tracker        *activity.Tracker
	lastSync       time.Time
	failure        string // of the last sync, empty when it worked
}

// Init does the first load and schedules the next one.
func (a *PackageSync) Init(_ ...any) error {
	a.sync()
	a.schedule()
	return nil
}

// HandleMessage loads the changed packages, unless the engine is idle (ADR-0051).
func (a *PackageSync) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case packageSyncNowMsg:
		a.sync()
	case packageSyncTick:
		if !a.tracker.Skip(a.lastSync) {
			a.sync()
		}
		a.schedule()
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

func (a *PackageSync) sync() {
	a.lastSync = time.Now()
	if failure := a.newFailure(a.packageService.LoadChanged()); failure != "" {
		a.Log().Error("failed to load changed packages: %s", failure)
	}
}

// newFailure returns what to log about a sync, or nothing when the one before failed the same way: a
// package whose definition is gone fails on every sync.
func (a *PackageSync) newFailure(err error) string {
	failure := ""
	if err != nil {
		failure = err.Error()
	}
	if failure == a.failure {
		return ""
	}
	a.failure = failure
	return failure
}

func (a *PackageSync) schedule() {
	if _, err := a.SendAfter(a.PID(), packageSyncTick{}, a.interval); err != nil {
		a.Log().Error("failed to schedule the package sync: %s", err)
	}
}
