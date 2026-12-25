package actors

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

const cronSchema = "daily"

// cronGraphs serves schemas from a repository without the package registry.
type cronGraphs struct {
	services.GraphService
	repo   repositories.GraphRepository
	broken bool
}

func (g *cronGraphs) ListSchemas() ([]repositories.GraphSchemaListItem, error) {
	return g.repo.List()
}

func (g *cronGraphs) FindByID(id string) (*workflow.Graph, error) {
	if g.broken {
		return nil, errors.New("database is away")
	}
	return g.repo.FindByID(id)
}

type quietLog struct{}

func (quietLog) Info(string, ...any)    {}
func (quietLog) Warning(string, ...any) {}
func (quietLog) Error(string, ...any)   {}

// cronCluster is a few replicas on one store, with a clock the test moves.
type cronCluster struct {
	t         *testing.T
	graphs    *cronGraphs
	workflows repositories.WorkflowRepository
	schedules repositories.ScheduleRepository
	claims    idempotency.Store
	engines   []*cronEngine

	mu        sync.Mutex
	clock     time.Time
	saveFails bool // like in a replica that dies before it saves the workflow
	deaf      bool // messages are lost, like in a replica that dies after it
	started   []messaging.TriggerWorkflowMessage
	canceled  []string
}

func newCronCluster(t *testing.T, replicas int, cfg workflow.CronConfig) *cronCluster {
	t.Helper()
	workflows := repositories.NewMemoryWorkflowRepository()
	c := &cronCluster{
		t: t, workflows: workflows, clock: cronTime("2026-12-20T00:00:00Z"),
		graphs:    &cronGraphs{repo: repositories.NewMemoryGraphRepository()},
		schedules: repositories.NewMemoryScheduleRepository(workflows),
		claims:    idempotency.NewMemoryStore(context.Background()),
	}
	c.save(&workflow.TriggerConfig{Type: workflow.TriggerCron, Cron: &cfg})
	for range replicas {
		c.engines = append(c.engines, c.newEngine())
	}
	c.step()
	return c
}

func cronTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return at.UTC()
}

func (c *cronCluster) newEngine() *cronEngine {
	e := newCronEngine(cronEngineDeps{graphs: c.graphs, acceptor: c, schedules: c.schedules, claims: c.claims, claimTTL: time.Hour})
	e.log, e.now = quietLog{}, c.now
	e.send = func(msg messaging.Message) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.deaf {
			return nil
		}
		if msg.Type == messaging.CancelWorkflow {
			cancel, err := msg.CancelWorkflowMessage()
			c.canceled = append(c.canceled, cancel.WorkflowID.String())
			return err
		}
		trigger, err := msg.TriggerWorkflowMessage()
		c.started = append(c.started, trigger)
		return err
	}
	return e
}

// Accept saves workflows as a replica does.
func (c *cronCluster) Accept(schemaID string, id pkgwf.ID, input map[string]any, environment string) error {
	c.mu.Lock()
	fails := c.saveFails
	c.mu.Unlock()
	if fails {
		return errors.New("database is away")
	}
	acceptor := services.NewWorkflowAcceptor(&config.Config{}, c.graphs, c.workflows, repositories.NewMemoryClaimRepository())
	return acceptor.Accept(schemaID, id, input, environment)
}

// Accepted is not asked by the schedules.
func (c *cronCluster) Accepted(pkgwf.ID) bool { return true }

func (c *cronCluster) save(trigger *workflow.TriggerConfig) {
	c.t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID, schema.TriggerConfig = cronSchema, trigger
	graph, err := workflow.NewGraph(schema)
	require.NoError(c.t, err)
	require.NoError(c.t, c.graphs.repo.Save(graph))
}

func (c *cronCluster) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clock
}

// goTo moves the clock and lets every replica act at the same time.
func (c *cronCluster) goTo(value string) {
	c.mu.Lock()
	c.clock = cronTime(value)
	c.mu.Unlock()
	c.step()
}

func (c *cronCluster) step() {
	var wg sync.WaitGroup
	for _, e := range c.engines {
		wg.Go(func() { e.step(true) })
	}
	wg.Wait()
}

// dates returns the date input of the workflows started so far, in order.
func (c *cronCluster) dates() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	dates := make([]string, len(c.started))
	for i, msg := range c.started {
		dates[i], _ = msg.Input["date"].(string)
	}
	return dates
}

// finish stores the i-th started workflow in the given state.
func (c *cronCluster) finish(i int, state workflow.State) {
	c.t.Helper()
	c.mu.Lock()
	msg := c.started[i]
	c.mu.Unlock()
	graph, err := c.graphs.FindByID(msg.SchemaID)
	require.NoError(c.t, err)
	wf := workflow.New(msg.WorkflowID, graph, msg.Environment)
	wf.SetState(state)
	require.NoError(c.t, c.workflows.Save(wf))
}

func (c *cronCluster) runs() []schedule.RunStatus {
	c.t.Helper()
	runs, _, err := c.schedules.ListRuns(cronSchema, 1, 1000)
	require.NoError(c.t, err)
	out := make([]schedule.RunStatus, len(runs))
	for i, run := range runs {
		out[len(runs)-1-i] = run.Status // oldest first
	}
	return out
}

func dailyCron(change func(cfg *workflow.CronConfig)) workflow.CronConfig {
	cfg := workflow.CronConfig{
		Expression: "0 6 * * *", Timezone: "UTC", Environment: "staging",
		Input: map[string]any{"date": "{{schedule.date}}"},
	}
	if change != nil {
		change(&cfg)
	}
	return cfg
}

func TestCronEngine_OneReplicaStartsEachRun(t *testing.T) {
	c := newCronCluster(t, 4, dailyCron(nil))
	assert.Empty(t, c.dates(), "a new schedule starts nothing before its time")

	c.goTo("2026-12-20T06:00:00Z")
	c.goTo("2026-12-20T06:00:01Z")
	c.finish(0, workflow.StateFinished)
	c.goTo("2026-12-21T06:00:00Z")

	assert.Equal(t, []string{"2026-12-20", "2026-12-21"}, c.dates())
	assert.Equal(t, "staging", c.started[0].Environment)
}

func TestCronEngine_WaitsUntilTheNextSlot(t *testing.T) {
	c := newCronCluster(t, 1, dailyCron(nil))
	c.goTo("2026-12-20T05:59:50Z")

	assert.Equal(t, 10*time.Second, c.engines[0].step(false))
}

func TestCronEngine_ARunDoesNotPutOffTheNextSync(t *testing.T) {
	c := newCronCluster(t, 1, dailyCron(nil))
	synced := c.clock

	c.clock = synced.Add(25 * time.Second)

	assert.Equal(t, 5*time.Second, c.engines[0].step(false))
}

func TestCronEngine_IdleLeavesTheDatabaseAlone(t *testing.T) {
	c := newCronCluster(t, 1, dailyCron(nil))
	e := c.engines[0]
	e.skip = func(time.Time) bool { return true }
	e.graphs, e.schedules = nil, nil // any use panics
	c.clock = cronTime("2026-12-20T03:00:00Z")

	assert.Equal(t, cronSyncInterval, e.step(false))

	e.graphs, e.schedules = c.graphs, c.schedules
	c.clock = cronTime("2026-12-20T06:00:00Z")
	e.step(false)
	assert.Equal(t, []string{"2026-12-20"}, c.dates(), "a slot that is due wakes it")
}

func TestCronEngine_CatchUpAfterDowntime(t *testing.T) {
	c := newCronCluster(t, 3, dailyCron(func(cfg *workflow.CronConfig) { cfg.CatchUp = workflow.CatchUpAll }))
	c.engines = []*cronEngine{c.newEngine(), c.newEngine()} // all replicas restarted days later

	c.goTo("2026-12-22T12:00:00Z")
	c.step()
	assert.Equal(t, []string{"2026-12-20"}, c.dates(), "one run at a time")
	c.finish(0, workflow.StateError)
	c.step()
	c.step()
	c.finish(1, workflow.StateFinished)
	c.step()
	c.step()
	c.finish(2, workflow.StateFinished)
	c.step()

	assert.Equal(t, []string{"2026-12-20", "2026-12-21", "2026-12-22"}, c.dates())
	backfills, err := c.schedules.ListBackfills(cronSchema)
	require.NoError(t, err)
	require.Len(t, backfills, 1)
	assert.Equal(t, schedule.BackfillFinished, backfills[0].Status)
	assert.Equal(t, 3, backfills[0].Runs)
}

func TestCronEngine_WithoutCatchUpMissedRunsStayOut(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))

	c.goTo("2026-12-22T12:00:00Z")
	c.goTo("2026-12-23T06:00:00Z")

	assert.Equal(t, []string{"2026-12-23"}, c.dates())
}

func TestCronEngine_PausedStartsNothing(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	_, err := c.schedules.Pause(cronSchema, "", c.now())
	require.NoError(t, err)
	// The clock moves before the replicas hear of the pause.
	c.clock = cronTime("2026-12-20T06:00:00Z")
	for _, e := range c.engines {
		e.lastSync = c.clock
		e.step(false)
	}
	assert.Empty(t, c.dates())

	c.goTo("2026-12-21T12:00:00Z")
	_, err = c.schedules.Resume(cronSchema, c.now(), nil)
	require.NoError(t, err)
	c.goTo("2026-12-22T06:00:00Z")

	assert.Equal(t, []string{"2026-12-22"}, c.dates())
}

func TestCronEngine_Overlap(t *testing.T) {
	tests := map[string]struct {
		started  []string
		statuses []schedule.RunStatus
		canceled int
	}{
		workflow.OverlapAllow:  {[]string{"2026-12-20", "2026-12-21"}, []schedule.RunStatus{"started", "started"}, 0},
		workflow.OverlapSkip:   {[]string{"2026-12-20"}, []schedule.RunStatus{"started", "skipped"}, 0},
		workflow.OverlapWait:   {[]string{"2026-12-20"}, []schedule.RunStatus{"started", "waiting"}, 0},
		workflow.OverlapCancel: {[]string{"2026-12-20", "2026-12-21"}, []schedule.RunStatus{"started", "started"}, 1},
	}
	for overlap, want := range tests {
		t.Run(overlap, func(t *testing.T) {
			c := newCronCluster(t, 3, dailyCron(func(cfg *workflow.CronConfig) { cfg.Overlap = overlap }))
			c.goTo("2026-12-20T06:00:00Z")
			c.finish(0, workflow.StateRunning)

			c.goTo("2026-12-21T06:00:00Z")
			c.step()

			assert.Equal(t, want.started, c.dates())
			assert.Equal(t, want.statuses, c.runs())
			require.Len(t, c.canceled, want.canceled)
			if want.canceled == 1 {
				assert.Equal(t, c.started[0].WorkflowID.String(), c.canceled[0])
			}
		})
	}
}

func TestCronEngine_WaitingRunsGoOneByOne(t *testing.T) {
	c := newCronCluster(t, 3, dailyCron(func(cfg *workflow.CronConfig) { cfg.Overlap = workflow.OverlapWait }))
	c.goTo("2026-12-20T06:00:00Z")
	c.finish(0, workflow.StateRunning)
	c.goTo("2026-12-21T06:00:00Z")
	c.goTo("2026-12-22T06:00:00Z")

	c.finish(0, workflow.StateFinished)
	c.step()
	c.step()
	c.step()

	assert.Equal(t, []string{"2026-12-20", "2026-12-21"}, c.dates(), "it still has the date it stands for")
	assert.Equal(t, []schedule.RunStatus{"ended", "started", "waiting"}, c.runs())
	c.finish(1, workflow.StateFinished)
	c.step()
	assert.Equal(t, []string{"2026-12-20", "2026-12-21", "2026-12-22"}, c.dates())
}

func (c *cronCluster) backfill(change func(b *schedule.Backfill)) *schedule.Backfill {
	c.t.Helper()
	def, err := schedule.NewDefinition(cronSchema, dailyCron(nil))
	require.NoError(c.t, err)
	b := schedule.NewBackfill(def, schedule.OriginRequest, cronTime("2026-12-01T00:00:00Z"), cronTime("2026-12-05T23:59:59Z"), c.now())
	if change != nil {
		change(b)
	}
	require.NoError(c.t, c.schedules.CreateBackfill(b))
	return b
}

func TestCronEngine_BackfillKeepsToItsConcurrency(t *testing.T) {
	c := newCronCluster(t, 3, dailyCron(nil))
	_, err := c.schedules.Pause(cronSchema, "", c.now()) // a backfill runs while the schedule is paused
	require.NoError(t, err)
	b := c.backfill(func(b *schedule.Backfill) { b.Concurrency = 2 })

	c.step()
	c.step()
	assert.ElementsMatch(t, []string{"2026-12-01", "2026-12-02"}, c.dates())
	for i := range 5 {
		c.finish(i, workflow.StateFinished)
		c.step()
		c.step()
	}

	assert.ElementsMatch(t, []string{"2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04", "2026-12-05"}, c.dates())
	got, err := c.schedules.GetBackfill(cronSchema, b.ID)
	require.NoError(t, err)
	assert.Equal(t, schedule.BackfillFinished, got.Status)
}

func TestCronEngine_BackfillLeavesOutWhatRan(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	first := c.backfill(func(b *schedule.Backfill) { b.Concurrency = 5 })
	c.step()
	c.step()
	require.Len(t, c.dates(), 5)
	for i, date := range c.dates() {
		state := workflow.StateFinished
		if date == "2026-12-03" {
			state = workflow.StateError
		}
		c.finish(i, state)
	}
	second := c.backfill(nil)

	c.step()
	c.step()
	c.step()

	assert.Equal(t, []string{"2026-12-03"}, c.dates()[5:], "only the run that failed")
	for id, want := range map[string]schedule.BackfillStatus{first.ID: schedule.BackfillFinished, second.ID: schedule.BackfillRunning} {
		b, err := c.schedules.GetBackfill(cronSchema, id)
		require.NoError(t, err)
		assert.Equal(t, want, b.Status)
	}
}

// The replica reads the backfill, and another one starts the last run before it reads which runs are done.
func TestCronEngine_BackfillDoesNotEndWhileAnotherReplicaStartsItsLastRun(t *testing.T) {
	c := newCronCluster(t, 1, dailyCron(nil))
	b := c.backfill(func(b *schedule.Backfill) { b.Concurrency = 5 })
	late, err := c.schedules.GetBackfill(cronSchema, b.ID)
	require.NoError(t, err)
	c.step()
	require.Len(t, c.dates(), 5)

	c.engines[0].stepBackfill(c.engines[0].entries[cronSchema].def, late, nil)

	got, err := c.schedules.GetBackfill(cronSchema, b.ID)
	require.NoError(t, err)
	assert.Equal(t, schedule.BackfillRunning, got.Status)
}

func TestCronEngine_StartsAgainWhatWasNotSaved(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	c.saveFails = true
	c.goTo("2026-12-20T06:00:00Z")
	c.saveFails = false
	c.goTo("2026-12-20T06:00:30Z")
	assert.Empty(t, c.dates())

	c.goTo("2026-12-20T06:01:00Z")
	c.goTo("2026-12-20T06:02:30Z")

	assert.Equal(t, []string{"2026-12-20"}, c.dates())
	assert.Equal(t, dailyWorkflowID(), c.started[0].WorkflowID.String())
}

func TestCronEngine_LeavesASavedWorkflowToTheRecovery(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	c.deaf = true
	c.goTo("2026-12-20T06:00:00Z")
	c.deaf = false

	c.goTo("2026-12-20T06:02:00Z")
	c.goTo("2026-12-20T06:04:00Z")

	assert.Empty(t, c.dates(), "a second start could meet the one of the recovery")
	waiting, err := c.workflows.FindByState(workflow.StateUntriggered)
	require.NoError(t, err)
	assert.Equal(t, []string{dailyWorkflowID()}, waiting)
}

// A replica stops for over a minute right before it saves the workflow. Another one starts the run
// meanwhile, and the first one goes on when that is running or has already ended.
func TestCronEngine_ALateStartDoesNotRunTheDayAgain(t *testing.T) {
	for _, state := range []workflow.State{workflow.StateUntriggered, workflow.StateRunning, workflow.StateFinished} {
		t.Run(state.String(), func(t *testing.T) {
			c := newCronCluster(t, 2, dailyCron(nil))
			c.saveFails = true
			c.goTo("2026-12-20T06:00:00Z")
			c.saveFails = false
			active, err := c.schedules.ActiveRuns()
			require.NoError(t, err)
			require.Len(t, active, 1)
			c.goTo("2026-12-20T06:01:00Z")
			require.Equal(t, []string{"2026-12-20"}, c.dates())
			c.finish(0, state)

			stopped := c.engines[0]
			stopped.trigger(stopped.entries[cronSchema].def, active[0])
			c.goTo("2026-12-20T06:05:00Z")

			assert.Equal(t, []string{"2026-12-20"}, c.dates())
			saved, err := c.workflows.Get(dailyWorkflowID())
			require.NoError(t, err)
			assert.Equal(t, state, saved.State())
		})
	}
}

// dailyWorkflowID is the workflow of the run of 20 December.
func dailyWorkflowID() string {
	return schedule.WorkflowID(cronSchema, cronTime("2026-12-20T06:00:00Z"), "")
}

func TestCronEngine_ReplicaOfAnOlderVersionTookTheSlot(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	slot := cronTime("2026-12-20T06:00:00Z")
	c.claims.CheckAndSet("cron:"+cronSchema+":"+slot.Local().Format(time.RFC3339), "other-workflow", time.Hour)

	c.goTo("2026-12-20T06:00:00Z")
	c.goTo("2026-12-21T06:00:00Z")

	assert.Equal(t, []string{"2026-12-21"}, c.dates())
}

func TestCronEngine_FollowsTheSchema(t *testing.T) {
	c := newCronCluster(t, 2, dailyCron(nil))
	changed := dailyCron(func(cfg *workflow.CronConfig) { cfg.Expression = "0 1 * * *" })
	c.save(&workflow.TriggerConfig{Type: workflow.TriggerCron, Cron: &changed})
	c.goTo("2026-12-20T02:00:00Z")
	c.goTo("2026-12-21T01:00:00Z")
	assert.Equal(t, []string{"2026-12-21"}, c.dates(), "a new expression starts from the change on")

	c.graphs.broken = true
	c.step()
	_, err := c.schedules.Get(cronSchema)
	require.NoError(t, err, "a schema that cannot be read keeps its state")

	c.graphs.broken = false
	c.save(nil)
	c.goTo("2026-12-22T01:00:00Z")
	assert.Len(t, c.dates(), 1)
	_, err = c.schedules.Get(cronSchema)
	assert.ErrorIs(t, err, repositories.ErrScheduleNotFound)
	assert.False(t, slices.ContainsFunc(c.engines, func(e *cronEngine) bool { return len(e.entries) > 0 }))
}
