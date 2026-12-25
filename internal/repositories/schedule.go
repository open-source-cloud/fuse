package repositories

import (
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/schedule"
)

var (
	// ErrScheduleNotFound is returned when a schema has no stored schedule.
	ErrScheduleNotFound = errors.New("schedule not found")
	// ErrBackfillNotFound is returned when a schema has no backfill with that id.
	ErrBackfillNotFound = errors.New("backfill not found")
)

// SkippedRunRetention is how long a skipped run stays listed. It has no execution to go away with.
const SkippedRunRetention = 30 * 24 * time.Hour

// ScheduleRepository stores the state of cron triggers (ADR-0081). The methods that return a bool
// are atomic compare-and-sets: they return false, changing nothing, when another replica was first.
type ScheduleRepository interface {
	// List returns every schedule, ordered by schema.
	List() ([]*schedule.State, error)
	// Get returns the schedule of a schema, or ErrScheduleNotFound.
	Get(schemaID string) (*schedule.State, error)
	// Create stores a new schedule. It returns false when the schema already has one.
	Create(state *schedule.State) (bool, error)
	// Redefine sets a new expression, timezone and cursor, and cancels the backfills in progress,
	// whose periods belong to the old expression. old is the state it replaces.
	Redefine(old, state *schedule.State) (bool, error)
	// Delete removes a schedule with its runs and backfills.
	Delete(schemaID string) error
	// Pause puts a schedule on hold. It returns false when it already is.
	Pause(schemaID, reason string, at time.Time) (bool, error)
	// Resume ends the hold and moves the cursor, and stores the backfill, if any, that runs what
	// the schedule missed. It returns false when the schedule is not paused.
	Resume(schemaID string, cursor time.Time, missed *schedule.Backfill) (bool, error)
	// Advance moves the cursor of a schedule that is not paused from one point to another, and
	// stores the runs and the backfill, if any, for the slots in between.
	Advance(schemaID string, from, to time.Time, runs []*schedule.Run, missed *schedule.Backfill) (bool, error)

	// ActiveRuns returns the runs of every schedule that wait, start or were open when last
	// looked at, oldest slot first.
	ActiveRuns() ([]*schedule.Run, error)
	// ListRuns returns a page of the runs of a schema, latest slot first, and how many there are.
	ListRuns(schemaID string, page, size int) ([]*schedule.Run, int, error)
	// SlotsDone returns the slots after one point and up to another that need no new run: their
	// workflow is open, finished, or was deleted since.
	SlotsDone(schemaID string, after, to time.Time) ([]time.Time, error)
	// Dispatch marks a run as starting. run is the state it was read in.
	Dispatch(run *schedule.Run, at time.Time) (bool, error)
	// SetRunStatus moves a run from one status to another.
	SetRunStatus(workflowID string, from, to schedule.RunStatus) (bool, error)

	// CreateBackfill stores a new backfill.
	CreateBackfill(b *schedule.Backfill) error
	// RunningBackfills returns the backfills in progress of every schedule, oldest first.
	RunningBackfills() ([]*schedule.Backfill, error)
	// ListBackfills returns the backfills of a schema, latest first.
	ListBackfills(schemaID string) ([]*schedule.Backfill, error)
	// GetBackfill returns one backfill of a schema, or ErrBackfillNotFound.
	GetBackfill(schemaID, backfillID string) (*schedule.Backfill, error)
	// AdvanceBackfill moves the cursor of a backfill in progress to the slot of run and stores run.
	AdvanceBackfill(backfillID string, from time.Time, run *schedule.Run) (bool, error)
	// EndBackfill finishes or cancels a backfill in progress.
	EndBackfill(backfillID string, status schedule.BackfillStatus, at time.Time) (bool, error)
}
