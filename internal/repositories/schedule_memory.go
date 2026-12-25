package repositories

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// MemoryScheduleRepository is the in-memory ScheduleRepository.
type MemoryScheduleRepository struct {
	mu        sync.RWMutex
	workflows WorkflowRepository
	states    map[string]*schedule.State
	runs      map[string]*schedule.Run // by workflow id
	backfills []*schedule.Backfill
}

// compile-time assertion.
var _ ScheduleRepository = (*MemoryScheduleRepository)(nil)

// NewMemoryScheduleRepository creates a new in-memory ScheduleRepository. The states of the
// workflows come from workflows.
func NewMemoryScheduleRepository(workflows WorkflowRepository) *MemoryScheduleRepository {
	return &MemoryScheduleRepository{
		workflows: workflows,
		states:    make(map[string]*schedule.State),
		runs:      make(map[string]*schedule.Run),
	}
}

// List returns copies of every schedule.
func (r *MemoryScheduleRepository) List() ([]*schedule.State, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*schedule.State, 0, len(r.states))
	for _, s := range r.states {
		out = append(out, s.Clone())
	}
	slices.SortFunc(out, func(a, b *schedule.State) int { return strings.Compare(a.SchemaID, b.SchemaID) })
	return out, nil
}

// Get returns a copy of the schedule of a schema.
func (r *MemoryScheduleRepository) Get(schemaID string) (*schedule.State, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.states[schemaID]
	if !ok {
		return nil, ErrScheduleNotFound
	}
	return s.Clone(), nil
}

// Create stores a new schedule.
func (r *MemoryScheduleRepository) Create(state *schedule.State) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.states[state.SchemaID]; exists {
		return false, nil
	}
	r.states[state.SchemaID] = state.Clone()
	return true, nil
}

// Redefine sets a new expression, timezone and cursor.
func (r *MemoryScheduleRepository) Redefine(old, state *schedule.State) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.states[old.SchemaID]
	if !ok || s.Expression != old.Expression || s.Timezone != old.Timezone || !s.Cursor.Equal(old.Cursor) {
		return false, nil
	}
	s.Expression, s.Timezone, s.Cursor = state.Expression, state.Timezone, state.Cursor
	now := time.Now().UTC()
	for _, b := range r.backfills {
		if b.SchemaID == old.SchemaID && b.Status == schedule.BackfillRunning {
			b.Status, b.EndedAt = schedule.BackfillCancelled, &now
		}
	}
	return true, nil
}

// Delete removes a schedule with its runs and backfills.
func (r *MemoryScheduleRepository) Delete(schemaID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.states, schemaID)
	for id, run := range r.runs {
		if run.SchemaID == schemaID {
			delete(r.runs, id)
		}
	}
	r.backfills = slices.DeleteFunc(r.backfills, func(b *schedule.Backfill) bool { return b.SchemaID == schemaID })
	return nil
}

// Pause puts a schedule on hold.
func (r *MemoryScheduleRepository) Pause(schemaID, reason string, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.states[schemaID]
	if !ok || s.Paused() {
		return false, nil
	}
	s.PausedAt, s.PauseReason = &at, reason
	return true, nil
}

// Resume ends the hold.
func (r *MemoryScheduleRepository) Resume(schemaID string, cursor time.Time, missed *schedule.Backfill) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.states[schemaID]
	if !ok || !s.Paused() {
		return false, nil
	}
	s.PausedAt, s.PauseReason, s.Cursor = nil, "", cursor
	r.addBackfill(missed)
	return true, nil
}

// Advance moves the cursor and stores the runs of the slots in between.
func (r *MemoryScheduleRepository) Advance(schemaID string, from, to time.Time, runs []*schedule.Run, missed *schedule.Backfill) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.states[schemaID]
	if !ok || s.Paused() || !s.Cursor.Equal(from) {
		return false, nil
	}
	s.Cursor = to
	r.addBackfill(missed)
	for _, run := range runs {
		r.addRun(run)
	}
	for id, run := range r.runs {
		if run.SchemaID == schemaID && run.Status == schedule.RunSkipped && run.ScheduledFor.Before(to.Add(-SkippedRunRetention)) {
			delete(r.runs, id)
		}
	}
	return true, nil
}

// ActiveRuns returns the runs that still have something to do.
func (r *MemoryScheduleRepository) ActiveRuns() ([]*schedule.Run, error) {
	runs := r.selectRuns((*schedule.Run).Active)
	slices.Reverse(runs)
	return runs, nil
}

// ListRuns returns a page of the runs of a schema, latest slot first.
func (r *MemoryScheduleRepository) ListRuns(schemaID string, page, size int) ([]*schedule.Run, int, error) {
	runs := r.selectRuns(func(run *schedule.Run) bool { return run.SchemaID == schemaID })
	start := min((page-1)*size, len(runs))
	return runs[start:min(start+size, len(runs))], len(runs), nil
}

// SlotsDone returns the slots that need no new run.
func (r *MemoryScheduleRepository) SlotsDone(schemaID string, after, to time.Time) ([]time.Time, error) {
	runs := r.selectRuns(func(run *schedule.Run) bool {
		return run.SchemaID == schemaID && run.Status != schedule.RunSkipped &&
			run.ScheduledFor.After(after) && !run.ScheduledFor.After(to)
	})
	slots := make([]time.Time, 0, len(runs))
	for _, run := range runs {
		if run.WorkflowState != workflow.StateError.String() && run.WorkflowState != workflow.StateCancelled.String() {
			slots = append(slots, run.ScheduledFor)
		}
	}
	return slots, nil
}

// Dispatch marks a run as starting.
func (r *MemoryScheduleRepository) Dispatch(run *schedule.Run, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[run.WorkflowID]
	if !ok || stored.Status != run.Status || !sameTime(stored.DispatchedAt, run.DispatchedAt) {
		return false, nil
	}
	stored.Status, stored.DispatchedAt = schedule.RunStarting, &at
	return true, nil
}

// SetRunStatus moves a run from one status to another.
func (r *MemoryScheduleRepository) SetRunStatus(workflowID string, from, to schedule.RunStatus) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[workflowID]
	if !ok || run.Status != from {
		return false, nil
	}
	run.Status = to
	return true, nil
}

// CreateBackfill stores a new backfill.
func (r *MemoryScheduleRepository) CreateBackfill(b *schedule.Backfill) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.states[b.SchemaID]; !ok {
		return ErrScheduleNotFound
	}
	r.addBackfill(b)
	return nil
}

// RunningBackfills returns the backfills in progress, oldest first.
func (r *MemoryScheduleRepository) RunningBackfills() ([]*schedule.Backfill, error) {
	return r.selectBackfills(func(b *schedule.Backfill) bool { return b.Status == schedule.BackfillRunning }), nil
}

// ListBackfills returns the backfills of a schema, latest first.
func (r *MemoryScheduleRepository) ListBackfills(schemaID string) ([]*schedule.Backfill, error) {
	found := r.selectBackfills(func(b *schedule.Backfill) bool { return b.SchemaID == schemaID })
	slices.Reverse(found)
	return found, nil
}

// GetBackfill returns one backfill of a schema.
func (r *MemoryScheduleRepository) GetBackfill(schemaID, backfillID string) (*schedule.Backfill, error) {
	found := r.selectBackfills(func(b *schedule.Backfill) bool { return b.SchemaID == schemaID && b.ID == backfillID })
	if len(found) == 0 {
		return nil, ErrBackfillNotFound
	}
	return found[0], nil
}

// AdvanceBackfill moves the cursor of a backfill to the slot of run and stores run.
func (r *MemoryScheduleRepository) AdvanceBackfill(backfillID string, from time.Time, run *schedule.Run) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.runningBackfill(backfillID)
	if b == nil || !b.Cursor.Equal(from) {
		return false, nil
	}
	b.Cursor = run.ScheduledFor
	r.addRun(run)
	return true, nil
}

// EndBackfill finishes or cancels a backfill in progress.
func (r *MemoryScheduleRepository) EndBackfill(backfillID string, status schedule.BackfillStatus, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.runningBackfill(backfillID)
	if b == nil {
		return false, nil
	}
	b.Status, b.EndedAt = status, &at
	return true, nil
}

// addBackfill and addRun store copies. The caller holds the lock.
func (r *MemoryScheduleRepository) addBackfill(b *schedule.Backfill) {
	if b != nil {
		r.backfills = append(r.backfills, b.Clone())
	}
}

func (r *MemoryScheduleRepository) addRun(run *schedule.Run) {
	if _, exists := r.runs[run.WorkflowID]; !exists {
		r.runs[run.WorkflowID] = run.Clone()
	}
}

// runningBackfill returns a stored backfill in progress. The caller holds the lock.
func (r *MemoryScheduleRepository) runningBackfill(id string) *schedule.Backfill {
	for _, b := range r.backfills {
		if b.ID == id && b.Status == schedule.BackfillRunning {
			return b
		}
	}
	return nil
}

// selectRuns returns copies of the matching runs with the state of their workflow, latest slot first.
func (r *MemoryScheduleRepository) selectRuns(match func(*schedule.Run) bool) []*schedule.Run {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*schedule.Run, 0)
	for _, run := range r.runs {
		if !match(run) {
			continue
		}
		c := run.Clone()
		if wf, err := r.workflows.Get(run.WorkflowID); err == nil {
			c.WorkflowState = wf.State().String()
		}
		found = append(found, c)
	}
	slices.SortFunc(found, func(a, b *schedule.Run) int {
		return cmp.Or(b.ScheduledFor.Compare(a.ScheduledFor), strings.Compare(b.WorkflowID, a.WorkflowID))
	})
	return found
}

func (r *MemoryScheduleRepository) selectBackfills(match func(*schedule.Backfill) bool) []*schedule.Backfill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*schedule.Backfill, 0)
	for _, b := range r.backfills {
		if !match(b) {
			continue
		}
		c := b.Clone()
		for _, run := range r.runs {
			if run.BackfillID == b.ID {
				c.Runs++
			}
		}
		found = append(found, c)
	}
	return found
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
