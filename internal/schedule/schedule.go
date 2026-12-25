// Package schedule holds the state of cron triggers: where each one stands, the runs it started and
// the past periods it was asked to run (ADR-0081). It has no storage and no actors.
package schedule

import (
	"time"

	"github.com/google/uuid"
)

// State is where the schedule of one schema stands.
type State struct {
	SchemaID string
	// Expression and Timezone are the definition Cursor belongs to. When the schema has another
	// one, the schedule starts over from the moment of the change.
	Expression string
	Timezone   string
	// Cursor is the point up to which every slot was handled. Replicas move it with a
	// compare-and-set, so one of them handles each slot.
	Cursor      time.Time
	PausedAt    *time.Time
	PauseReason string
}

// Paused reports whether the schedule is on hold.
func (s *State) Paused() bool { return s.PausedAt != nil }

// Clone returns a copy that shares nothing.
func (s *State) Clone() *State {
	c := *s
	c.PausedAt = clonePtr(s.PausedAt)
	return &c
}

// RunStatus is what happened to one run of a schedule.
type RunStatus string

const (
	// RunWaiting means the run starts when the one before it ends.
	RunWaiting RunStatus = "waiting"
	// RunStarting means the workflow was asked to start and is not saved yet.
	RunStarting RunStatus = "starting"
	// RunStarted means the workflow is saved and was open when last looked at.
	RunStarted RunStatus = "started"
	// RunEnded means the workflow ended.
	RunEnded RunStatus = "ended"
	// RunSkipped means the run never starts, because another one was still going.
	RunSkipped RunStatus = "skipped"
)

// Run is one slot of a schedule: the time it stands for and the workflow it starts.
type Run struct {
	WorkflowID   string
	SchemaID     string
	ScheduledFor time.Time
	// BackfillID is the backfill the run belongs to, or empty when the schedule started it on time.
	BackfillID   string
	Status       RunStatus
	DispatchedAt *time.Time
	// WorkflowState is the state of the workflow, or empty when there is none. It is read, not stored.
	WorkflowState string
}

// Active reports whether the run still has something to do.
func (r *Run) Active() bool {
	return r.Status == RunWaiting || r.Status == RunStarting || r.Status == RunStarted
}

// Clone returns a copy that shares nothing.
func (r *Run) Clone() *Run {
	c := *r
	c.DispatchedAt = clonePtr(r.DispatchedAt)
	return &c
}

// Origin says what created a backfill.
type Origin string

const (
	// OriginRequest is a period someone asked for.
	OriginRequest Origin = "request"
	// OriginCatchUp is what the engine missed while it was down.
	OriginCatchUp Origin = "catch-up"
	// OriginResume is what a paused schedule missed.
	OriginResume Origin = "resume"
)

// BackfillStatus is the status of a backfill.
type BackfillStatus string

const (
	// BackfillRunning means there are runs to start or runs that did not end.
	BackfillRunning BackfillStatus = "running"
	// BackfillFinished means every run was started and ended.
	BackfillFinished BackfillStatus = "finished"
	// BackfillCancelled means no more runs start.
	BackfillCancelled BackfillStatus = "cancelled"
)

// Backfill runs the slots of a past period, oldest first.
type Backfill struct {
	ID       string
	SchemaID string
	Origin   Origin
	// From and To are both part of the period.
	From time.Time
	To   time.Time
	// Cursor is the last slot handled. The next one is the first after it.
	Cursor time.Time
	// Concurrency is how many runs may be open at once.
	Concurrency int
	// Rerun also runs the slots that already ran.
	Rerun     bool
	Status    BackfillStatus
	CreatedAt time.Time
	EndedAt   *time.Time
	// Runs counts the runs created so far. It is read, not stored.
	Runs int
}

// Clone returns a copy that shares nothing.
func (b *Backfill) Clone() *Backfill {
	c := *b
	c.EndedAt = clonePtr(b.EndedAt)
	return &c
}

// runNamespace scopes the workflow ids derived from slots.
var runNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://github.com/open-source-cloud/fuse/schedule"))

// WorkflowID derives the id of the workflow of a slot, so every replica names the same one and a
// start that is sent again cannot run twice.
func WorkflowID(schemaID string, slot time.Time, backfillID string) string {
	key := schemaID + "\x00" + slot.UTC().Format(time.RFC3339) + "\x00" + backfillID
	return uuid.NewSHA1(runNamespace, []byte(key)).String()
}

// NewRun creates the run of a slot.
func NewRun(schemaID string, slot time.Time, backfillID string, status RunStatus) *Run {
	return &Run{
		WorkflowID:   WorkflowID(schemaID, slot, backfillID),
		SchemaID:     schemaID,
		ScheduledFor: slot.UTC(),
		BackfillID:   backfillID,
		Status:       status,
	}
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
