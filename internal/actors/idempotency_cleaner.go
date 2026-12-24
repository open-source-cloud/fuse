package actors

import (
	"fmt"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/idempotency"
)

const (
	// idempotencyCleanupInterval is how often expired keys are deleted.
	idempotencyCleanupInterval = time.Hour
	// idempotencyCleanupBatchSize bounds how many keys one message deletes.
	idempotencyCleanupBatchSize = 500
)

// IdempotencyCleanerFactory is the factory for the IdempotencyCleaner.
type IdempotencyCleanerFactory ActorFactory[*IdempotencyCleaner]

// NewIdempotencyCleanerFactory creates the factory. It is empty, and the actor is not started, when
// the store deletes expired keys by itself, as the one in memory does.
func NewIdempotencyCleanerFactory(store idempotency.Store, tracker *activity.Tracker) *IdempotencyCleanerFactory {
	deleter, ok := store.(idempotency.ExpiredDeleter)
	if !ok {
		return &IdempotencyCleanerFactory{}
	}
	return &IdempotencyCleanerFactory{
		Factory: func() gen.ProcessBehavior {
			return &IdempotencyCleaner{store: deleter, tracker: tracker}
		},
	}
}

// IdempotencyCleaner deletes expired idempotency keys from the database (ADR-0017). It does not
// depend on EXECUTION_RETENTION, because every key has its own expiry. It runs on every replica.
type IdempotencyCleaner struct {
	act.Actor

	store   idempotency.ExpiredDeleter
	tracker *activity.Tracker
	lastRun time.Time
}

// Init schedules the first check.
func (a *IdempotencyCleaner) Init(_ ...any) error {
	if _, err := a.SendAfter(a.PID(), cleanupTickMsg{}, cleanupTick); err != nil {
		return fmt.Errorf("failed to schedule idempotency cleanup: %w", err)
	}
	return nil
}

// HandleMessage starts a cleanup when one is due and works through it batch by batch.
func (a *IdempotencyCleaner) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case cleanupTickMsg:
		// An idle engine must not wake a sleeping database for this (ADR-0051).
		if time.Since(a.lastRun) < idempotencyCleanupInterval || !a.tracker.DatabaseAwake(2*cleanupTick) {
			a.schedule(cleanupTickMsg{}, cleanupTick)
			return nil
		}
		a.lastRun = time.Now()
		a.clean()
	case cleanupBatchMsg:
		a.clean()
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

func (a *IdempotencyCleaner) clean() {
	found, err := a.store.DeleteExpired(idempotencyCleanupBatchSize)
	if err != nil {
		a.Log().Error("failed to delete expired idempotency keys: %s", err)
	}
	if err == nil && found == idempotencyCleanupBatchSize {
		a.schedule(cleanupBatchMsg{}, cleanupBatchPause)
		return
	}
	a.schedule(cleanupTickMsg{}, cleanupTick)
}

func (a *IdempotencyCleaner) schedule(message any, after time.Duration) {
	if _, err := a.SendAfter(a.PID(), message, after); err != nil {
		a.Log().Error("failed to schedule idempotency cleanup: %s", err)
	}
}
