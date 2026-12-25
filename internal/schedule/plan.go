package schedule

import (
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	// lateGrace is how late a slot may start and still count as on time.
	lateGrace = time.Minute
	// defaultCatchUpWindow is how far back a catch-up looks when the trigger does not say.
	defaultCatchUpWindow = 7 * 24 * time.Hour
	// maxWaitingRuns is how many runs of a schema can wait for the one before them.
	maxWaitingRuns = 100
)

// Plan is what to do about the slots of a schedule up to now.
type Plan struct {
	// To is the new cursor.
	To time.Time
	// Runs are the runs to store. The ones in RunStarting must be started.
	Runs []*Run
	// Replaced are open runs that the first starting run takes the place of.
	Replaced []*Run
	// Missed runs the slots nobody started in time, when the trigger asks for that.
	Missed *Backfill
	// Dropped is the last slot that was missed and stays out, or zero.
	Dropped time.Time
}

// PlanSlots decides about the slots after the cursor. open are the runs of the schema that the
// schedule started or queued and that did not end. It returns nil when no slot is due.
func PlanSlots(def *Definition, cursor time.Time, open []*Run, now time.Time) *Plan {
	if next := def.Next(cursor); next.IsZero() || next.After(now) {
		return nil
	}
	plan := &Plan{To: cursor}
	if late := def.Last(cursor, now.Add(-lateGrace)); !late.IsZero() {
		plan.To = late
		plan.Missed = missedBackfill(def, cursor, late, now)
		if plan.Missed == nil {
			plan.Dropped = late
		}
	}
	var slots []time.Time
	for slot := def.Next(plan.To); !slot.IsZero() && !slot.After(now); slot = def.Next(slot) {
		slots = append(slots, slot)
		plan.To = slot
	}
	plan.addRuns(def, slots, open)
	return plan
}

// missedBackfill returns the backfill for the slots after the cursor up to last, the latest missed.
func missedBackfill(def *Definition, cursor, last, now time.Time) *Backfill {
	window := def.Config.CatchUpWindow.Duration()
	if window <= 0 {
		window = defaultCatchUpWindow
	}
	from := last
	if def.Config.CatchUp == workflow.CatchUpAll {
		from = def.Next(def.Skip(cursor, now.Add(-window)))
	}
	enabled := def.Config.CatchUp == workflow.CatchUpAll || def.Config.CatchUp == workflow.CatchUpLast
	if !enabled || last.Before(now.Add(-window)) || from.After(last) {
		return nil
	}
	return NewBackfill(def, OriginCatchUp, from, last, now)
}

// NewBackfill creates a backfill of the slots from one point to another, both included, that starts
// one run at a time.
func NewBackfill(def *Definition, origin Origin, from, to, now time.Time) *Backfill {
	return &Backfill{
		ID:          uuid.NewString(),
		SchemaID:    def.SchemaID,
		Origin:      origin,
		From:        from.UTC(),
		To:          to.UTC(),
		Cursor:      def.Before(from),
		Concurrency: 1,
		Status:      BackfillRunning,
		CreatedAt:   now.UTC().Truncate(time.Microsecond),
	}
}

// addRuns applies the overlap policy to the slots that are on time.
func (p *Plan) addRuns(def *Definition, slots []time.Time, open []*Run) {
	busy := len(open) > 0
	waiting := 0
	for _, run := range open {
		if run.Status == RunWaiting {
			waiting++
		}
	}
	for i, slot := range slots {
		status := RunStarting
		switch def.Config.Overlap {
		case workflow.OverlapSkip:
			if busy {
				status = RunSkipped
			}
		case workflow.OverlapWait:
			if busy {
				status = RunWaiting
				if waiting++; waiting > maxWaitingRuns {
					status = RunSkipped
				}
			}
		case workflow.OverlapCancel:
			if i < len(slots)-1 {
				status = RunSkipped
			} else {
				p.Replaced = slices.Clone(open)
			}
		}
		busy = true
		p.Runs = append(p.Runs, NewRun(def.SchemaID, slot, "", status))
	}
}

// NextSlot returns the next slot of a backfill that is not in done, or the zero time when no slot
// is left.
func (b *Backfill) NextSlot(def *Definition, done map[time.Time]bool) time.Time {
	for slot := def.Next(b.Cursor); !slot.IsZero() && !slot.After(b.To); slot = def.Next(slot) {
		if b.Rerun || !done[slot] {
			return slot
		}
	}
	return time.Time{}
}
