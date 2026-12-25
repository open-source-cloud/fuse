package actors

import (
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRetentionRepo struct {
	batchCleanups int
	expired       []repositories.ExpiredExecution
	broken        map[string]bool
	finds         int
	deleted       []string
}

func (r *fakeRetentionRepo) FindExpired(_ time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	r.finds++
	var page []repositories.ExpiredExecution
	for _, e := range r.expired {
		if e.RowID > afterRowID && len(page) < limit {
			page = append(page, e)
		}
	}
	return page, nil
}

func (r *fakeRetentionRepo) DeleteReplayBatches(time.Duration) (int, error) {
	r.batchCleanups++
	return 0, nil
}

func (r *fakeRetentionRepo) Delete(id string, _ time.Duration) (bool, error) {
	if r.broken[id] {
		return false, errors.New("bucket not reachable")
	}
	r.deleted = append(r.deleted, id)
	return true, nil
}

type cleanerProcess struct {
	claimProcess
	scheduled any
}

func (p *cleanerProcess) SendAfter(_ any, message any, _ time.Duration) (gen.CancelFunc, error) {
	p.scheduled = message
	return func() bool { return true }, nil
}

func newCleaner(repo *fakeRetentionRepo, idle config.IdleConfig) (*ExecutionCleaner, *cleanerProcess) {
	cfg := &config.Config{
		Retention: config.RetentionConfig{Period: 24 * time.Hour, CleanupInterval: time.Hour},
		Idle:      idle,
	}
	process := &cleanerProcess{claimProcess: claimProcess{log: &claimLog{}}}
	actor := &ExecutionCleaner{config: cfg.Retention, store: repo, tracker: activity.NewTracker(cfg)}
	actor.Process = process
	return actor, process
}

func TestExecutionCleaner_WorksThroughTheBacklogPastFailures(t *testing.T) {
	repo := &fakeRetentionRepo{broken: map[string]bool{"b": true}}
	total := cleanupBatchSize + 1
	for i := range total {
		id := "a"
		if i == 0 {
			id = "b"
		}
		repo.expired = append(repo.expired, repositories.ExpiredExecution{RowID: int64(i + 1), WorkflowID: id})
	}
	actor, process := newCleaner(repo, config.IdleConfig{})

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, cleanupBatchMsg{}, process.scheduled, "a full batch is followed by another")
	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupBatchMsg{}))

	assert.Len(t, repo.deleted, total-1)
	assert.Equal(t, 1, actor.failed)
	assert.Equal(t, 1, repo.batchCleanups, "once per cleanup, not per batch of executions")
	assert.Equal(t, cleanupTickMsg{}, process.scheduled)

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, 2, repo.finds, "the next cleanup waits for the interval")
}

func TestExecutionCleaner_DoesNotWakeTheDatabase(t *testing.T) {
	repo := &fakeRetentionRepo{}
	actor, _ := newCleaner(repo, config.IdleConfig{After: time.Nanosecond, CheckInterval: time.Hour})
	time.Sleep(time.Millisecond)
	require.True(t, actor.tracker.SetIdle(true))

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Zero(t, repo.finds, "the engine is idle")

	actor.tracker.HeartbeatSent()
	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, 1, repo.finds, "the idle check has just used the database")
}

func TestNewExecutionCleanerFactory_OffWithoutPeriodOrDatabase(t *testing.T) {
	on := &config.Config{Retention: config.RetentionConfig{Period: 24 * time.Hour, CleanupInterval: time.Hour}}

	assert.Nil(t, NewExecutionCleanerFactory(&config.Config{}, &fakeRetentionRepo{}, nil).Factory)
	assert.Nil(t, NewExecutionCleanerFactory(on, nil, nil).Factory)
	assert.NotNil(t, NewExecutionCleanerFactory(on, &fakeRetentionRepo{}, nil).Factory)
}
