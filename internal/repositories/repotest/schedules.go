package repotest

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// ScheduleStores holds the repositories of one empty database.
type ScheduleStores struct {
	Schedules repositories.ScheduleRepository
	Graphs    repositories.GraphRepository
	Workflows repositories.WorkflowRepository
}

type scheduleSuite struct{ ScheduleStores }

// slotStart is a slot of a schedule that runs every hour.
var slotStart = time.Date(2030, 3, 1, 10, 0, 0, 0, time.UTC)

// Schedules checks a ScheduleRepository.
func Schedules(t *testing.T, stores ScheduleStores) {
	t.Helper()
	s := &scheduleSuite{stores}
	for name, test := range map[string]func(*scheduleSuite, *testing.T){
		"a schema has one schedule":                 (*scheduleSuite).createsOnce,
		"a new definition cancels its backfills":    (*scheduleSuite).redefines,
		"pause and resume":                          (*scheduleSuite).pausesAndResumes,
		"one of many replicas advances":             (*scheduleSuite).advancesOnce,
		"runs are listed with their workflow":       (*scheduleSuite).listsRuns,
		"a slot is done unless its workflow failed": (*scheduleSuite).slotsDone,
		"one of many replicas dispatches a run":     (*scheduleSuite).dispatchesOnce,
		"old skipped runs go":                       (*scheduleSuite).prunesSkipped,
		"a backfill advances and ends":              (*scheduleSuite).backfills,
		"delete takes runs and backfills":           (*scheduleSuite).deletes,
	} {
		t.Run(name, func(t *testing.T) { test(s, t) })
	}
}

// create stores a schema with a schedule and returns the schema id.
func (s *scheduleSuite) create(t *testing.T) *schedule.State {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = "schedule-" + pkgwf.NewID().String()
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, s.Graphs.Save(graph))
	state := &schedule.State{SchemaID: schema.ID, Expression: "0 * * * *", Timezone: "America/Sao_Paulo", Cursor: slotStart}
	created, err := s.Schedules.Create(state)
	require.NoError(t, err)
	require.True(t, created)
	return state
}

func (s *scheduleSuite) reload(t *testing.T, schemaID string) *schedule.State {
	t.Helper()
	state, err := s.Schedules.Get(schemaID)
	require.NoError(t, err)
	return state
}

// execute stores the workflow of a run in the given state.
func (s *scheduleSuite) execute(t *testing.T, run *schedule.Run, state workflow.State) {
	t.Helper()
	graph, err := s.Graphs.FindByID(run.SchemaID)
	require.NoError(t, err)
	wf := workflow.New(pkgwf.ID(run.WorkflowID), graph, "default")
	wf.SetState(state)
	require.NoError(t, s.Workflows.Save(wf))
}

func newBackfill(schemaID string) *schedule.Backfill {
	return &schedule.Backfill{
		ID: pkgwf.NewID().String(), SchemaID: schemaID, Origin: schedule.OriginRequest,
		From: slotStart.Add(-48 * time.Hour), To: slotStart, Cursor: slotStart.Add(-49 * time.Hour),
		Concurrency: 2, Rerun: true, Status: schedule.BackfillRunning, CreatedAt: slotStart,
	}
}

// raceCount runs fn on many goroutines and counts how many times it returned true.
func raceCount(t *testing.T, fn func() (bool, error)) int32 {
	t.Helper()
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			ok, err := fn()
			assert.NoError(t, err)
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	return wins.Load()
}

func (s *scheduleSuite) createsOnce(t *testing.T) {
	state := s.create(t)
	other := state.Clone()
	other.Expression = "@daily"

	created, err := s.Schedules.Create(other)

	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, state, s.reload(t, state.SchemaID))
	all, err := s.Schedules.List()
	require.NoError(t, err)
	assert.Contains(t, all, state)
	_, err = s.Schedules.Get("none")
	assert.ErrorIs(t, err, repositories.ErrScheduleNotFound)
}

func (s *scheduleSuite) redefines(t *testing.T) {
	old := s.create(t)
	b := newBackfill(old.SchemaID)
	require.NoError(t, s.Schedules.CreateBackfill(b))
	changed := old.Clone()
	changed.Expression, changed.Timezone, changed.Cursor = "@daily", "", slotStart.Add(time.Minute)

	wins := raceCount(t, func() (bool, error) { return s.Schedules.Redefine(old, changed) })

	assert.EqualValues(t, 1, wins)
	assert.Equal(t, changed, s.reload(t, old.SchemaID))
	got, err := s.Schedules.GetBackfill(old.SchemaID, b.ID)
	require.NoError(t, err)
	assert.Equal(t, schedule.BackfillCancelled, got.Status)
	assert.NotNil(t, got.EndedAt)
}

func (s *scheduleSuite) pausesAndResumes(t *testing.T) {
	id := s.create(t).SchemaID
	at := slotStart.Add(time.Minute)

	paused, err := s.Schedules.Pause(id, "holiday", at)
	require.NoError(t, err)
	assert.True(t, paused)
	again, err := s.Schedules.Pause(id, "other", at.Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, again)
	got := s.reload(t, id)
	assert.Equal(t, &at, got.PausedAt)
	assert.Equal(t, "holiday", got.PauseReason)
	moved, err := s.Schedules.Advance(id, slotStart, slotStart.Add(time.Hour), nil, nil)
	require.NoError(t, err)
	assert.False(t, moved, "a paused schedule does not advance")

	missed := newBackfill(id)
	cursor := slotStart.Add(5 * time.Hour)
	wins := raceCount(t, func() (bool, error) { return s.Schedules.Resume(id, cursor, missed) })

	assert.EqualValues(t, 1, wins)
	got = s.reload(t, id)
	assert.False(t, got.Paused())
	assert.Empty(t, got.PauseReason)
	assert.Equal(t, cursor, got.Cursor)
	list, err := s.Schedules.ListBackfills(id)
	require.NoError(t, err)
	assert.Equal(t, []*schedule.Backfill{missed}, list)
}

func (s *scheduleSuite) advancesOnce(t *testing.T) {
	id := s.create(t).SchemaID
	slot := slotStart.Add(time.Hour)
	missed := newBackfill(id)

	wins := raceCount(t, func() (bool, error) {
		run := schedule.NewRun(id, slot, "", schedule.RunStarting)
		run.DispatchedAt = &slot
		return s.Schedules.Advance(id, slotStart, slot, []*schedule.Run{run}, missed)
	})

	assert.EqualValues(t, 1, wins)
	assert.Equal(t, slot, s.reload(t, id).Cursor)
	runs, total, err := s.Schedules.ListRuns(id, 1, 10)
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	want := schedule.NewRun(id, slot, "", schedule.RunStarting)
	want.DispatchedAt = &slot
	assert.Equal(t, []*schedule.Run{want}, runs)
	backfills, err := s.Schedules.ListBackfills(id)
	require.NoError(t, err)
	assert.Len(t, backfills, 1)
}

// runAt stores a run in the given status, some hours after the cursor.
func (s *scheduleSuite) runAt(t *testing.T, id string, hours int, status schedule.RunStatus) *schedule.Run {
	t.Helper()
	cursor := s.reload(t, id).Cursor
	run := schedule.NewRun(id, slotStart.Add(time.Duration(hours)*time.Hour), "", status)
	moved, err := s.Schedules.Advance(id, cursor, run.ScheduledFor, []*schedule.Run{run}, nil)
	require.NoError(t, err)
	require.True(t, moved)
	return run
}

func (s *scheduleSuite) listsRuns(t *testing.T) {
	id := s.create(t).SchemaID
	started := s.runAt(t, id, 1, schedule.RunStarted)
	s.runAt(t, id, 2, schedule.RunEnded)
	waiting := s.runAt(t, id, 3, schedule.RunWaiting)
	s.execute(t, started, workflow.StateSleeping)

	latest, total, err := s.Schedules.ListRuns(id, 1, 2)
	require.NoError(t, err)
	assert.Equal(t, 3, total)
	require.Len(t, latest, 2)
	assert.Equal(t, waiting, latest[0])
	oldest, _, err := s.Schedules.ListRuns(id, 2, 2)
	require.NoError(t, err)
	require.Len(t, oldest, 1)
	assert.Equal(t, "sleeping", oldest[0].WorkflowState)
	past, _, err := s.Schedules.ListRuns(id, 3, 2)
	require.NoError(t, err)
	assert.Empty(t, past)

	active, err := s.Schedules.ActiveRuns()
	require.NoError(t, err)
	var ids []string
	for _, run := range active {
		if run.SchemaID == id {
			ids = append(ids, run.WorkflowID)
		}
	}
	assert.Equal(t, []string{started.WorkflowID, waiting.WorkflowID}, ids)
}

func (s *scheduleSuite) slotsDone(t *testing.T) {
	id := s.create(t).SchemaID
	s.execute(t, s.runAt(t, id, 1, schedule.RunEnded), workflow.StateFinished)
	s.execute(t, s.runAt(t, id, 2, schedule.RunEnded), workflow.StateError)
	s.execute(t, s.runAt(t, id, 3, schedule.RunEnded), workflow.StateCancelled)
	s.runAt(t, id, 4, schedule.RunSkipped)
	s.runAt(t, id, 5, schedule.RunWaiting)
	s.execute(t, s.runAt(t, id, 6, schedule.RunStarted), workflow.StateRunning)

	done, err := s.Schedules.SlotsDone(id, slotStart, slotStart.Add(6*time.Hour))
	require.NoError(t, err)
	assert.ElementsMatch(t, []time.Time{
		slotStart.Add(time.Hour), slotStart.Add(5 * time.Hour), slotStart.Add(6 * time.Hour),
	}, done)

	part, err := s.Schedules.SlotsDone(id, slotStart.Add(time.Hour), slotStart.Add(5*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []time.Time{slotStart.Add(5 * time.Hour)}, part, "the first bound is left out, the last is not")
}

func (s *scheduleSuite) dispatchesOnce(t *testing.T) {
	id := s.create(t).SchemaID
	waiting := s.runAt(t, id, 1, schedule.RunWaiting)

	wins := raceCount(t, func() (bool, error) { return s.Schedules.Dispatch(waiting, slotStart) })
	assert.EqualValues(t, 1, wins)

	starting := waiting.Clone()
	starting.Status, starting.DispatchedAt = schedule.RunStarting, &slotStart
	wins = raceCount(t, func() (bool, error) { return s.Schedules.Dispatch(starting, slotStart.Add(time.Minute)) })
	assert.EqualValues(t, 1, wins, "a start is sent again by one replica")

	wins = raceCount(t, func() (bool, error) {
		return s.Schedules.SetRunStatus(waiting.WorkflowID, schedule.RunStarting, schedule.RunStarted)
	})
	assert.EqualValues(t, 1, wins)
}

func (s *scheduleSuite) prunesSkipped(t *testing.T) {
	id := s.create(t).SchemaID
	s.runAt(t, id, 1, schedule.RunSkipped)
	s.runAt(t, id, 2, schedule.RunEnded)
	latest := s.runAt(t, id, 32*24, schedule.RunSkipped)

	runs, total, err := s.Schedules.ListRuns(id, 1, 10)

	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Equal(t, latest.WorkflowID, runs[0].WorkflowID)
	assert.Equal(t, schedule.RunEnded, runs[1].Status)
}

func (s *scheduleSuite) backfills(t *testing.T) {
	id := s.create(t).SchemaID
	b := newBackfill(id)
	require.NoError(t, s.Schedules.CreateBackfill(b))
	other := newBackfill(id)
	require.NoError(t, s.Schedules.CreateBackfill(other))

	wins := raceCount(t, func() (bool, error) {
		run := schedule.NewRun(id, b.From, b.ID, schedule.RunStarting)
		return s.Schedules.AdvanceBackfill(b.ID, b.Cursor, run)
	})
	assert.EqualValues(t, 1, wins)

	got, err := s.Schedules.GetBackfill(id, b.ID)
	require.NoError(t, err)
	want := b.Clone()
	want.Cursor, want.Runs = b.From, 1
	assert.Equal(t, want, got)
	list, err := s.Schedules.ListBackfills(id)
	require.NoError(t, err)
	assert.Equal(t, []*schedule.Backfill{other, want}, list)

	wins = raceCount(t, func() (bool, error) {
		return s.Schedules.EndBackfill(b.ID, schedule.BackfillCancelled, slotStart)
	})
	assert.EqualValues(t, 1, wins)
	moved, err := s.Schedules.AdvanceBackfill(b.ID, b.From, schedule.NewRun(id, b.To, b.ID, schedule.RunStarting))
	require.NoError(t, err)
	assert.False(t, moved, "a cancelled backfill starts nothing")
	running, err := s.Schedules.RunningBackfills()
	require.NoError(t, err)
	assert.Contains(t, running, other)
	for _, r := range running {
		assert.NotEqual(t, b.ID, r.ID)
	}
	_, err = s.Schedules.GetBackfill("other", b.ID)
	assert.ErrorIs(t, err, repositories.ErrBackfillNotFound)
}

func (s *scheduleSuite) deletes(t *testing.T) {
	state := s.create(t)
	id := state.SchemaID
	b := newBackfill(id)
	require.NoError(t, s.Schedules.CreateBackfill(b))
	s.runAt(t, id, 1, schedule.RunEnded)

	require.NoError(t, s.Schedules.Delete(id))

	_, err := s.Schedules.Get(id)
	require.ErrorIs(t, err, repositories.ErrScheduleNotFound)
	created, err := s.Schedules.Create(state)
	require.NoError(t, err)
	assert.True(t, created)
	_, total, err := s.Schedules.ListRuns(id, 1, 10)
	require.NoError(t, err)
	assert.Zero(t, total)
	list, err := s.Schedules.ListBackfills(id)
	require.NoError(t, err)
	assert.Empty(t, list)
}
