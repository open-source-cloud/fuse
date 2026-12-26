package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// storedGraphs serves schemas from a repository without the package registry.
type storedGraphs struct {
	GraphService
	repo repositories.GraphRepository
}

func (g storedGraphs) FindByID(id string) (*workflow.Graph, error) { return g.repo.FindByID(id) }
func (g storedGraphs) ListSchemas() ([]repositories.GraphSchemaListItem, error) {
	return g.repo.List()
}

type scheduleFixture struct {
	*DefaultScheduleService
	clock time.Time
}

func newScheduleFixture(t *testing.T, triggers map[string]*workflow.TriggerConfig) *scheduleFixture {
	t.Helper()
	graphs := repositories.NewMemoryGraphRepository()
	for id, trigger := range triggers {
		schema := mocks.SmallTestGraphSchema()
		schema.ID, schema.TriggerConfig = id, trigger
		graph, err := workflow.NewGraph(schema)
		require.NoError(t, err)
		require.NoError(t, graphs.Save(graph))
	}
	f := &scheduleFixture{clock: time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)}
	f.DefaultScheduleService = &DefaultScheduleService{
		graphs: storedGraphs{repo: graphs},
		repo:   repositories.NewMemoryScheduleRepository(repositories.NewMemoryWorkflowRepository()),
		now:    func() time.Time { return f.clock },
	}
	return f
}

func cronTrigger(expression string, input map[string]any) *workflow.TriggerConfig {
	return &workflow.TriggerConfig{Type: workflow.TriggerCron, Cron: &workflow.CronConfig{
		Expression: expression, Timezone: "America/Sao_Paulo", Input: input,
	}}
}

var datedInput = map[string]any{"date": "{{schedule.date}}"}

func TestScheduleService_List(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{
		"broken": cronTrigger("daily", nil),
		"daily":  cronTrigger("0 6 * * *", datedInput),
		"hook":   {Type: workflow.TriggerWebhook},
		"none":   nil,
	})

	infos, err := s.List()

	require.NoError(t, err)
	require.Len(t, infos, 2)
	assert.Equal(t, "broken", infos[0].SchemaID)
	assert.Error(t, infos[0].Err)
	assert.Empty(t, infos[0].NextRuns)
	assert.Equal(t, "daily", infos[1].SchemaID)
	require.Len(t, infos[1].NextRuns, 5)
	assert.Equal(t, "2026-12-25T06:00:00-03:00", infos[1].NextRuns[0].Format(time.RFC3339))
}

func TestScheduleService_NotScheduled(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"hook": {Type: workflow.TriggerWebhook}})

	for schemaID, want := range map[string]error{"hook": ErrNoCronTrigger, "missing": repositories.ErrGraphNotFound} {
		_, err := s.Get(schemaID)
		require.ErrorIs(t, err, want)
		_, err = s.Pause(schemaID, "")
		require.ErrorIs(t, err, want)
		_, err = s.Resume(schemaID, false)
		require.ErrorIs(t, err, want)
		_, _, err = s.Runs(schemaID, 1, 10)
		require.ErrorIs(t, err, want)
		_, err = s.Backfills(schemaID)
		require.ErrorIs(t, err, want)
		_, _, err = s.Backfill(schemaID, BackfillRequest{From: "2026-12-01"})
		require.ErrorIs(t, err, want)
	}
}

func TestScheduleService_PauseAndResume(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})

	paused, err := s.Pause("daily", "holiday")
	require.NoError(t, err)
	assert.Equal(t, "holiday", paused.State.PauseReason)
	assert.Empty(t, paused.NextRuns)
	again, err := s.Pause("daily", "other")
	require.NoError(t, err)
	assert.Equal(t, "holiday", again.State.PauseReason)

	s.clock = s.clock.AddDate(0, 0, 3)
	resumed, err := s.Resume("daily", true)
	require.NoError(t, err)
	assert.False(t, resumed.State.Paused())
	assert.Equal(t, s.clock, resumed.State.Cursor)
	backfills, err := s.Backfills("daily")
	require.NoError(t, err)
	require.Len(t, backfills, 1)
	assert.Equal(t, schedule.OriginResume, backfills[0].Origin)
	assert.Equal(t, "2026-12-25T09:00:00Z", backfills[0].From.Format(time.RFC3339))

	_, err = s.Resume("daily", true)
	require.NoError(t, err)
	backfills, err = s.Backfills("daily")
	require.NoError(t, err)
	assert.Len(t, backfills, 1, "resuming twice runs nothing twice")
}

func TestScheduleService_Backfill(t *testing.T) {
	tests := map[string]struct {
		req       BackfillRequest
		wantSlots int
		from, to  string
		wantErr   string
	}{
		"a period of days": {
			req: BackfillRequest{From: "2026-12-01", To: "2026-12-23"}, wantSlots: 23,
			from: "2026-12-01T03:00:00Z", to: "2026-12-24T02:59:59Z",
		},
		"one day": {
			req: BackfillRequest{From: "2026-12-23"}, wantSlots: 1,
			from: "2026-12-23T03:00:00Z", to: "2026-12-24T02:59:59Z",
		},
		"up to now": {
			req: BackfillRequest{From: "2026-12-23", To: "2026-12-31", Concurrency: 50}, wantSlots: 2,
			from: "2026-12-23T03:00:00Z", to: "2026-12-24T15:00:00Z",
		},
		"times, both included": {
			req: BackfillRequest{From: "2026-12-22T06:00:00-03:00", To: "2026-12-23T06:00:00-03:00"}, wantSlots: 2,
			from: "2026-12-22T09:00:00Z", to: "2026-12-23T09:00:00Z",
		},
		"no from":          {req: BackfillRequest{}, wantErr: "from is required"},
		"bad date":         {req: BackfillRequest{From: "24/12/2026"}, wantErr: "from must be a date"},
		"bad to":           {req: BackfillRequest{From: "2026-12-01", To: "now"}, wantErr: "to must be a date"},
		"wrong way around": {req: BackfillRequest{From: "2026-12-02", To: "2026-12-01"}, wantErr: "from is after to"},
		"in the future":    {req: BackfillRequest{From: "2026-12-26"}, wantErr: "has not passed"},
		"no slot inside":   {req: BackfillRequest{From: "2026-12-23T10:00:00Z", To: "2026-12-23T11:00:00Z"}, wantErr: "nothing to run"},
		"too many slots":   {req: BackfillRequest{From: "1990-01-01", To: "2026-12-01"}, wantErr: "more than 10000"},
		"too many at once": {req: BackfillRequest{From: "2026-12-01", Concurrency: 51}, wantErr: "concurrency"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})

			b, slots, err := s.Backfill("daily", tt.req)

			if tt.wantErr != "" {
				require.ErrorIs(t, err, ErrInvalidScheduleRequest)
				assert.ErrorContains(t, err, tt.wantErr)
				list, listErr := s.Backfills("daily")
				require.NoError(t, listErr)
				assert.Empty(t, list)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantSlots, slots)
			assert.Equal(t, tt.from, b.From.Format(time.RFC3339))
			assert.Equal(t, tt.to, b.To.Format(time.RFC3339))
			assert.Equal(t, max(tt.req.Concurrency, 1), b.Concurrency)
		})
	}
}

func TestScheduleService_BackfillNeedsTheDateInTheInput(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", map[string]any{"a": 1})})

	_, _, err := s.Backfill("daily", BackfillRequest{From: "2026-12-01"})

	require.ErrorIs(t, err, ErrInvalidScheduleRequest)
	assert.ErrorContains(t, err, "{{schedule.date}}")
}

func TestScheduleService_BackfillLeavesTheNextSlotToTheSchedule(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})
	_, err := s.repo.Create(&schedule.State{
		SchemaID: "daily", Expression: "0 6 * * *", Timezone: "America/Sao_Paulo",
		Cursor: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)

	_, slots, err := s.Backfill("daily", BackfillRequest{From: "2026-12-22", To: "2026-12-24"})

	require.NoError(t, err)
	assert.Equal(t, 2, slots, "the slot of the 24th is due and not handled yet")
}

func TestScheduleService_CancelBackfill(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})
	b, _, err := s.Backfill("daily", BackfillRequest{From: "2026-12-01"})
	require.NoError(t, err)

	for range 2 {
		got, err := s.CancelBackfill("daily", b.ID)
		require.NoError(t, err)
		assert.Equal(t, schedule.BackfillCancelled, got.Status)
	}
	_, err = s.CancelBackfill("daily", "missing")
	assert.ErrorIs(t, err, repositories.ErrBackfillNotFound)
}

func TestScheduleService_DisabledSchema(t *testing.T) {
	s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})
	require.NoError(t, s.graphs.(storedGraphs).repo.Disable("daily", workflow.Disabled{At: s.clock}))

	info, err := s.Get("daily")
	require.NoError(t, err)
	assert.ErrorIs(t, info.Err, ErrSchemaDisabled)
	assert.Empty(t, info.NextRuns)
	list, err := s.List()
	require.NoError(t, err)
	assert.Len(t, list, 1, "it stays in the list")

	_, _, err = s.Backfill("daily", BackfillRequest{From: "2026-12-01"})
	require.ErrorIs(t, err, ErrSchemaDisabled)
	_, err = s.Pause("daily", "")
	require.NoError(t, err)
	_, err = s.Resume("daily", false)
	require.NoError(t, err)

	defs, skipped, err := LoadSchedules(s.graphs)
	require.NoError(t, err)
	assert.Empty(t, defs)
	assert.ErrorIs(t, skipped["daily"], ErrSchemaDisabled)
}

func TestScheduleService_ResumeRunsWhatWasMissedOnlyWhenAsked(t *testing.T) {
	for name, tt := range map[string]struct {
		pause, runMissed bool
		later            time.Duration
		want             int
	}{
		"asked for":                     {pause: true, runMissed: true, later: 48 * time.Hour, want: 1},
		"not asked for":                 {pause: true, later: 48 * time.Hour},
		"nothing was missed":            {pause: true, runMissed: true, later: time.Hour},
		"the schedule was never paused": {runMissed: true, later: 48 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScheduleFixture(t, map[string]*workflow.TriggerConfig{"daily": cronTrigger("0 6 * * *", datedInput)})
			_, err := s.Resume("daily", false) // stores the schedule
			require.NoError(t, err)
			if tt.pause {
				_, err = s.Pause("daily", "")
				require.NoError(t, err)
			}
			s.clock = s.clock.Add(tt.later)

			_, err = s.Resume("daily", tt.runMissed)

			require.NoError(t, err)
			backfills, err := s.Backfills("daily")
			require.NoError(t, err)
			assert.Len(t, backfills, tt.want)
		})
	}
}
