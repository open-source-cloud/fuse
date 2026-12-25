package actors

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// cronSyncInterval is how often the scheduler re-reads the schemas, so a cron trigger added,
	// changed or removed on any replica takes effect without a restart.
	cronSyncInterval = 30 * time.Second
	// cronBusyInterval is how often it looks at runs that wait or start and at backfills.
	cronBusyInterval = 2 * time.Second
	// cronRetryInterval is the wait after a slot that is due could not be handled.
	cronRetryInterval = time.Second
	// cronRestartAfter is how long a run may take to be saved before its start is sent again. The
	// replica that sent it may have died.
	cronRestartAfter = time.Minute
)

type cronEntry struct {
	def   *schedule.Definition
	state *schedule.State
}

func (e *cronEntry) due(now time.Time) bool {
	next := e.next()
	return !next.IsZero() && !next.After(now)
}

// next returns the next slot, or the zero time when the schedule is paused or has no more.
func (e *cronEntry) next() time.Time {
	if e.state.Paused() {
		return time.Time{}
	}
	return e.def.Next(e.state.Cursor)
}

type cronEngineDeps struct {
	graphs    services.GraphService
	acceptor  services.WorkflowAcceptor
	schedules repositories.ScheduleRepository
	claims    idempotency.Store
	claimTTL  time.Duration
}

// cronEngine starts the runs of cron triggers (ADR-0081). It is plain Go so it can be tested
// without ergo. Every replica has one, and they share the work through the schedule repository:
// whoever moves a cursor first starts the runs of the slots it passed.
type cronEngine struct {
	cronEngineDeps
	send func(messaging.Message) error
	skip func(last time.Time) bool // the engine is idle and can leave the database alone
	now  func() time.Time
	log  cronLog

	entries  map[string]*cronEntry
	skipped  map[string]error // schemas the last sync left out
	lastSync time.Time
	busy     bool // runs wait or start, or a backfill is in progress
}

// cronLog is the part of the actor log the engine uses.
type cronLog interface {
	Info(format string, args ...any)
	Warning(format string, args ...any)
	Error(format string, args ...any)
}

func newCronEngine(deps cronEngineDeps) *cronEngine {
	return &cronEngine{
		cronEngineDeps: deps,
		skip:           func(time.Time) bool { return false },
		now:            time.Now,
		entries:        make(map[string]*cronEntry),
	}
}

// step does everything that is due and returns how long to wait for the next step. changed says
// that a schedule was changed through the API.
func (e *cronEngine) step(changed bool) time.Duration {
	if changed || (e.now().Sub(e.lastSync) >= cronSyncInterval && !e.skip(e.lastSync)) {
		e.sync()
	}
	if changed || e.busy || e.anyDue() || !e.skip(e.lastSync) {
		if err := e.advance(); err != nil {
			e.log.Error("cron: %s", err)
		}
	}
	return e.delay()
}

func (e *cronEngine) anyDue() bool {
	now := e.now()
	for _, entry := range e.entries {
		if entry.due(now) {
			return true
		}
	}
	return false
}

func (e *cronEngine) delay() time.Duration {
	wait := cronSyncInterval
	if e.busy {
		wait = cronBusyInterval
	}
	now := e.now()
	// A step for a slot that was due does not put off the next sync.
	if left := cronSyncInterval - now.Sub(e.lastSync); left > 0 {
		wait = min(wait, left)
	}
	for _, entry := range e.entries {
		if next := entry.next(); !next.IsZero() {
			until := next.Sub(now)
			if until <= 0 {
				until = cronRetryInterval
			}
			wait = min(wait, until)
		}
	}
	return wait
}

// sync brings the schedules in line with the saved schemas.
func (e *cronEngine) sync() {
	// The states come first: a schedule another replica stores after this is not taken for one
	// whose schema lost its trigger.
	states, err := e.schedules.List()
	if err != nil {
		e.log.Error("cron: failed to list schedules: %s", err)
		return
	}
	defs, skipped, err := services.LoadSchedules(e.graphs)
	if err != nil {
		e.log.Error("cron: failed to list schemas: %s", err)
		return
	}
	now := e.now()
	e.lastSync = now

	stored := make(map[string]*schedule.State, len(states))
	for _, state := range states {
		stored[state.SchemaID] = state
	}
	entries := make(map[string]*cronEntry, len(defs))
	for schemaID, def := range defs {
		state, err := services.SyncSchedule(e.schedules, def, stored[schemaID], now)
		if err != nil {
			e.log.Error("cron: failed to store the schedule of schema %s: %s", schemaID, err)
			continue
		}
		if _, known := e.entries[schemaID]; !known {
			e.log.Info("cron: schedule %q of schema %s is on", def.Config.Spec(), schemaID)
		}
		entries[schemaID] = &cronEntry{def: def, state: state}
	}
	for schemaID, reason := range skipped {
		if e.skipped[schemaID] != nil {
			continue // once, and not on every sync
		}
		if errors.Is(reason, services.ErrSchemaDisabled) {
			e.log.Info("cron: schedule of schema %s is off: %s", schemaID, reason)
			continue
		}
		e.log.Warning("cron: schema %s is left out: %s", schemaID, reason)
	}
	e.skipped = skipped
	for schemaID := range stored {
		if defs[schemaID] != nil || skipped[schemaID] != nil {
			continue
		}
		if err := e.schedules.Delete(schemaID); err != nil {
			e.log.Error("cron: failed to delete the schedule of schema %s: %s", schemaID, err)
			continue
		}
		e.log.Info("cron: schedule of schema %s is gone", schemaID)
	}
	e.entries = entries
}

// advance looks at the runs in progress and starts the ones that are due.
func (e *cronEngine) advance() error {
	// The order matters: a backfill whose cursor is at the end was read before its last run, so
	// that run is among the active ones, and the backfill does not end early.
	backfills, err := e.schedules.RunningBackfills()
	if err != nil {
		return err
	}
	active, err := e.schedules.ActiveRuns()
	if err != nil {
		return err
	}
	active = e.reconcile(active)
	open := make(map[string][]*schedule.Run) // by backfill, or by schema when the schedule started them
	for _, run := range active {
		open[runOwner(run)] = append(open[runOwner(run)], run)
	}

	e.dropDisabled(backfills, open)
	e.busy = len(backfills) > 0
	for schemaID, entry := range e.entries {
		runs := e.promote(entry, open["schema:"+schemaID])
		e.startSlots(entry, runs)
		for _, run := range runs {
			e.busy = e.busy || run.Status != schedule.RunStarted
		}
	}
	seen := make(map[string]bool)
	for _, b := range backfills {
		// One backfill of a schema at a time, so two of them never run the same slot.
		if entry := e.entries[b.SchemaID]; entry != nil && !seen[b.SchemaID] {
			seen[b.SchemaID] = true
			e.stepBackfill(entry.def, b, open["backfill:"+b.ID])
		}
	}
	return nil
}

// dropDisabled forgets the schedules with something to start whose schema was turned off or deleted
// since the last sync, maybe on another replica. Their times would be used up without a run.
func (e *cronEngine) dropDisabled(backfills []*schedule.Backfill, open map[string][]*schedule.Run) {
	now := e.now()
	for schemaID, entry := range e.entries {
		active := entry.due(now) || len(open["schema:"+schemaID]) > 0 ||
			slices.ContainsFunc(backfills, func(b *schedule.Backfill) bool { return b.SchemaID == schemaID })
		if !active {
			continue
		}
		if refusal := newExecutionRefusal(e.graphs, schemaID); refusal != nil {
			e.log.Info("cron: schedule of schema %s stops: %s", schemaID, refusal)
			delete(e.entries, schemaID)
		}
	}
}

func runOwner(run *schedule.Run) string {
	if run.BackfillID != "" {
		return "backfill:" + run.BackfillID
	}
	return "schema:" + run.SchemaID
}

// reconcile records what became of the runs and returns the ones still open.
func (e *cronEngine) reconcile(active []*schedule.Run) []*schedule.Run {
	open := make([]*schedule.Run, 0, len(active))
	for _, run := range active {
		saved := run.WorkflowState != ""
		status := run.Status
		switch {
		case saved && workflow.State(run.WorkflowState).IsTerminal(), run.Status == schedule.RunStarted && !saved:
			status = schedule.RunEnded
		case saved:
			status = schedule.RunStarted
		case run.Status == schedule.RunStarting && e.now().Sub(*run.DispatchedAt) >= cronRestartAfter:
			e.restart(run)
		}
		if status != run.Status {
			if _, err := e.schedules.SetRunStatus(run.WorkflowID, run.Status, status); err != nil {
				e.log.Error("cron: failed to update run %s: %s", run.WorkflowID, err)
			}
			run.Status = status
		}
		if run.Active() {
			open = append(open, run)
		}
	}
	return open
}

// restart starts a run again whose workflow was not saved. The id of the workflow is the same, so
// only one start can save it.
func (e *cronEngine) restart(run *schedule.Run) {
	entry := e.entries[run.SchemaID]
	if entry == nil {
		return
	}
	if e.dispatch(entry.def, run) {
		e.log.Warning("cron: run %s of schema %s for %s did not start yet, sent it again",
			run.WorkflowID, run.SchemaID, run.ScheduledFor.Format(time.RFC3339))
	}
}

// dispatch starts a stored run, unless another replica did.
func (e *cronEngine) dispatch(def *schedule.Definition, run *schedule.Run) bool {
	first, err := e.schedules.Dispatch(run, e.now().UTC().Truncate(time.Microsecond))
	if err != nil {
		e.log.Error("cron: failed to start run %s: %s", run.WorkflowID, err)
	}
	if !first || err != nil {
		return false
	}
	run.Status = schedule.RunStarting
	e.trigger(def, run)
	return true
}

func (e *cronEngine) trigger(def *schedule.Definition, run *schedule.Run) {
	id, input := pkgwf.ID(run.WorkflowID), def.Config.InputFor(run.ScheduledFor.In(def.Location()))
	err := e.acceptor.Accept(run.SchemaID, id, input, def.Config.Environment)
	if errors.Is(err, repositories.ErrWorkflowExists) {
		// Whoever saved it starts it, and it may have ended already. A second start could run it twice.
		e.log.Info("cron: workflow %s of schema %s was already started", run.WorkflowID, run.SchemaID)
		return
	}
	if errors.Is(err, services.ErrSchemaDisabled) || errors.Is(err, repositories.ErrGraphNotFound) {
		// It must not start when the schema is turned on again, which can be days later.
		if _, err := e.schedules.SetRunStatus(run.WorkflowID, run.Status, schedule.RunSkipped); err != nil {
			e.log.Error("cron: failed to skip run %s: %s", run.WorkflowID, err)
		}
		return
	}
	if err != nil {
		// The run stays in "starting", so it is tried again after cronRestartAfter.
		e.log.Error("cron: failed to save workflow %s of schema %s: %s", run.WorkflowID, run.SchemaID, err)
		return
	}
	msg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(run.SchemaID, id, input, def.Config.Environment)
	if err := e.send(msg); err != nil {
		// It is saved, so the recovery or the claim sweep of any replica starts it (ADR-0018).
		e.log.Error("cron: failed to send the start of workflow %s of schema %s: %s", run.WorkflowID, run.SchemaID, err)
		return
	}
	e.log.Info("cron: started workflow %s of schema %s for %s", run.WorkflowID, run.SchemaID, run.ScheduledFor.Format(time.RFC3339))
}

// promote starts the oldest waiting run when no other run is open. It returns the open runs.
func (e *cronEngine) promote(entry *cronEntry, open []*schedule.Run) []*schedule.Run {
	if len(open) == 0 || entry.state.Paused() {
		return open
	}
	for _, run := range open {
		if run.Status != schedule.RunWaiting {
			return open
		}
	}
	e.dispatch(entry.def, open[0]) // they come oldest first
	return open
}

// startSlots starts the slots of a schedule that are due.
func (e *cronEngine) startSlots(entry *cronEntry, open []*schedule.Run) {
	now := e.now()
	if !entry.due(now) {
		return
	}
	schemaID := entry.def.SchemaID
	plan := schedule.PlanSlots(entry.def, entry.state.Cursor, open, now)
	runs := slices.DeleteFunc(plan.Runs, func(run *schedule.Run) bool { return !e.claim(entry.def, run) })
	at := now.UTC().Truncate(time.Microsecond)
	for _, run := range runs {
		if run.Status == schedule.RunStarting {
			run.DispatchedAt = &at
		}
	}
	first, err := e.schedules.Advance(schemaID, entry.state.Cursor, plan.To, runs, plan.Missed)
	if err != nil {
		e.log.Error("cron: failed to advance the schedule of schema %s: %s", schemaID, err)
		return
	}
	if !first {
		// Another replica was first, or the schedule was paused.
		if state, err := e.schedules.Get(schemaID); err == nil {
			entry.state = state
		}
		return
	}
	entry.state.Cursor = plan.To
	if plan.Missed != nil {
		e.log.Info("cron: running what schema %s missed from %s to %s", schemaID, plan.Missed.From.Format(time.RFC3339), plan.Missed.To.Format(time.RFC3339))
	}
	if !plan.Dropped.IsZero() {
		e.log.Warning("cron: schema %s missed its runs up to %s; triggerConfig.cron.catchUp is off", schemaID, plan.Dropped.Format(time.RFC3339))
	}
	for _, run := range runs {
		if run.Status == schedule.RunStarting {
			e.replace(plan.Replaced)
			e.trigger(entry.def, run)
		} else {
			e.log.Info("cron: run of schema %s for %s is %s, the one before it is still going", schemaID, run.ScheduledFor.Format(time.RFC3339), run.Status)
		}
	}
	e.busy = e.busy || len(runs) > 0 || plan.Missed != nil
}

// claim takes a slot in the store that versions without schedule states use, so a slot does not
// run twice while a deploy has replicas of both. They claim by the minute, in their local timezone.
func (e *cronEngine) claim(def *schedule.Definition, run *schedule.Run) bool {
	if run.Status != schedule.RunStarting || def.IsInterval() {
		return true
	}
	key := fmt.Sprintf("cron:%s:%s", run.SchemaID, run.ScheduledFor.Local().Format(time.RFC3339))
	owner, taken := e.claims.CheckAndSet(key, run.WorkflowID, e.claimTTL)
	return !taken || owner == run.WorkflowID
}

// replace cancels the open runs a new run takes the place of.
func (e *cronEngine) replace(open []*schedule.Run) {
	for _, run := range open {
		if run.Status == schedule.RunWaiting {
			if _, err := e.schedules.SetRunStatus(run.WorkflowID, schedule.RunWaiting, schedule.RunSkipped); err != nil {
				e.log.Error("cron: failed to skip run %s: %s", run.WorkflowID, err)
			}
			continue
		}
		if err := e.send(messaging.NewCancelWorkflowMessage(pkgwf.ID(run.WorkflowID), "replaced by the next scheduled run")); err != nil {
			e.log.Error("cron: failed to cancel workflow %s: %s", run.WorkflowID, err)
		}
	}
}

// stepBackfill starts the next runs of a backfill, or ends it when there is nothing left.
func (e *cronEngine) stepBackfill(def *schedule.Definition, b *schedule.Backfill, open []*schedule.Run) {
	if len(open) >= b.Concurrency {
		return
	}
	done, err := e.slotsDone(b)
	if err != nil {
		e.log.Error("cron: backfill %s: %s", b.ID, err)
		return
	}
	for running := len(open); running < b.Concurrency; running++ {
		slot := b.NextSlot(def, done)
		if slot.IsZero() {
			if running == 0 {
				e.finish(b)
			}
			return
		}
		run := schedule.NewRun(b.SchemaID, slot, b.ID, schedule.RunStarting)
		at := e.now().UTC().Truncate(time.Microsecond)
		run.DispatchedAt = &at
		first, err := e.schedules.AdvanceBackfill(b.ID, b.Cursor, run)
		if err != nil {
			e.log.Error("cron: backfill %s: %s", b.ID, err)
		}
		if !first || err != nil {
			return
		}
		b.Cursor = slot
		e.trigger(def, run)
	}
}

func (e *cronEngine) slotsDone(b *schedule.Backfill) (map[time.Time]bool, error) {
	if b.Rerun {
		return nil, nil
	}
	slots, err := e.schedules.SlotsDone(b.SchemaID, b.Cursor, b.To)
	if err != nil {
		return nil, err
	}
	done := make(map[time.Time]bool, len(slots))
	for _, slot := range slots {
		done[slot] = true
	}
	return done, nil
}

// finish ends a backfill with nothing left to start, unless another replica started a run since b was
// read: that run counts as done, but it is still open.
func (e *cronEngine) finish(b *schedule.Backfill) {
	current, err := e.schedules.GetBackfill(b.SchemaID, b.ID)
	if err != nil {
		e.log.Error("cron: failed to read backfill %s: %s", b.ID, err)
		return
	}
	if !current.Cursor.Equal(b.Cursor) {
		return
	}
	first, err := e.schedules.EndBackfill(b.ID, schedule.BackfillFinished, e.now().UTC().Truncate(time.Microsecond))
	if err != nil {
		e.log.Error("cron: failed to end backfill %s: %s", b.ID, err)
		return
	}
	if first {
		e.log.Info("cron: backfill %s of schema %s finished with %d runs", b.ID, b.SchemaID, b.Runs)
	}
}
