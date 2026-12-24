package actors

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/rs/zerolog/log"
)

const (
	// orphanInterval is how often the store is searched. Listing a large bucket takes many requests.
	orphanInterval = 24 * time.Hour
	// orphanFirstDelay keeps an engine that restarts often from searching at every start.
	orphanFirstDelay = time.Hour
)

// OrphanCleanerFactory is the factory for the OrphanCleaner.
type OrphanCleanerFactory ActorFactory[*OrphanCleaner]

// orphanObjects is what the cleaner needs from the object store.
type orphanObjects interface {
	objectstore.FolderLister
	DeletePrefix(ctx context.Context, prefix string) error
}

// NewOrphanCleanerFactory creates the factory. It is empty, and the actor is not started, when
// OBJECT_STORE_ORPHAN_AGE is 0, there is no database (store is nil) or the store cannot list.
func NewOrphanCleanerFactory(
	cfg *config.Config,
	store repositories.OrphanRepository,
	objects objectstore.ObjectStore,
	tracker *activity.Tracker,
) *OrphanCleanerFactory {
	if cfg.ObjectStore.OrphanAge <= 0 {
		return &OrphanCleanerFactory{}
	}
	lister, ok := objects.(orphanObjects)
	if store == nil || !ok {
		log.Warn().Msg("OBJECT_STORE_ORPHAN_AGE is ignored: it needs DB_DRIVER postgres or mysql")
		return &OrphanCleanerFactory{}
	}
	return &OrphanCleanerFactory{
		Factory: func() gen.ProcessBehavior {
			return &OrphanCleaner{age: cfg.ObjectStore.OrphanAge, store: store, objects: lister, tracker: tracker}
		},
	}
}

// orphanKind is a folder of the store with one folder per row of a table.
type orphanKind struct {
	prefix string
	known  func(ids []string) ([]string, error)
}

// OrphanCleaner deletes stored payloads whose execution or awakeable is not in the database, for
// example because the engine stopped between writing the payload and the row (ADR-0019). It runs on
// every replica; deleting the same folder twice does no harm.
type OrphanCleaner struct {
	act.Actor

	age     time.Duration
	store   repositories.OrphanRepository
	objects orphanObjects
	tracker *activity.Tracker

	lastRun time.Time
	// pending are the folders the search in progress still has to go through
	pending []orphanKind
	// next and stop read the names in the first of them
	next func() (string, error, bool)
	stop func()

	deleted int
}

// Init schedules the first check.
func (a *OrphanCleaner) Init(_ ...any) error {
	a.Log().Info("starting orphan cleaner (minimum age: %s, every: %s)", a.age, orphanInterval)
	a.lastRun = time.Now().Add(orphanFirstDelay - orphanInterval)
	if _, err := a.SendAfter(a.PID(), cleanupTickMsg{}, cleanupTick); err != nil {
		return fmt.Errorf("failed to schedule cleanup: %w", err)
	}
	return nil
}

// HandleMessage starts a search when one is due and works through it batch by batch.
func (a *OrphanCleaner) HandleMessage(_ gen.PID, message any) error {
	switch message.(type) {
	case cleanupTickMsg:
		// Like the ExecutionCleaner, it does not wake the database of an idle engine (ADR-0051).
		if time.Since(a.lastRun) < orphanInterval || !a.tracker.DatabaseAwake(2*cleanupTick) {
			a.schedule(cleanupTickMsg{}, cleanupTick)
			return nil
		}
		a.lastRun, a.deleted = time.Now(), 0
		a.pending = []orphanKind{
			{prefix: "workflows/", known: a.store.KnownWorkflows},
			{prefix: "awakeables/", known: a.store.KnownAwakeables},
		}
		a.step()
	case cleanupBatchMsg:
		a.step()
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

// step goes through one batch and schedules what comes after it.
func (a *OrphanCleaner) step() {
	more, err := a.batch(a.pending[0])
	if err != nil {
		// Without a complete answer from both the store and the database nothing is safe to delete.
		a.Log().Error("failed to look for orphan objects in %s: %s", a.pending[0].prefix, err)
	}
	if err != nil || !more {
		a.closeList()
		a.pending = a.pending[1:]
	}
	if len(a.pending) > 0 {
		a.schedule(cleanupBatchMsg{}, cleanupBatchPause)
		return
	}
	if a.deleted > 0 {
		a.Log().Info("deleted the payloads of %d execution(s) or awakeable(s) that are not in the database", a.deleted)
	}
	a.schedule(cleanupTickMsg{}, cleanupTick)
}

// batch deletes the orphans among the next folders. It reports whether there may be more.
func (a *OrphanCleaner) batch(kind orphanKind) (bool, error) {
	if a.next == nil {
		a.next, a.stop = iter.Pull2(a.objects.Folders(context.Background(), kind.prefix))
	}
	ids := make([]string, 0, cleanupBatchSize)
	more := true
	for range cleanupBatchSize {
		id, err, ok := a.next()
		if err != nil {
			return false, err
		}
		if !ok {
			more = false
			break
		}
		// The engine's own ids are UUIDs. A folder with another name was put there by someone else.
		if uuid.Validate(id) == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return more, nil
	}
	known, err := kind.known(ids)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if slices.Contains(known, id) {
			continue
		}
		if err := a.deleteOrphan(kind.prefix + id + "/"); err != nil {
			return false, err
		}
	}
	return more, nil
}

// deleteOrphan deletes a folder unless something was written there lately: the row of a payload
// comes after it.
func (a *OrphanCleaner) deleteOrphan(prefix string) error {
	modified, err := a.objects.LastModified(context.Background(), prefix)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if time.Since(modified) < a.age {
		return nil
	}
	if err := a.objects.DeletePrefix(context.Background(), prefix); err != nil {
		return err
	}
	a.deleted++
	return nil
}

func (a *OrphanCleaner) closeList() {
	if a.stop != nil {
		a.stop()
	}
	a.next, a.stop = nil, nil
}

func (a *OrphanCleaner) schedule(message any, after time.Duration) {
	if _, err := a.SendAfter(a.PID(), message, after); err != nil {
		a.Log().Error("failed to schedule cleanup: %s", err)
	}
}

// Terminate is called when the actor stops.
func (a *OrphanCleaner) Terminate(reason error) {
	a.closeList()
	a.Log().Info("orphan cleaner terminated: %s", reason)
}
