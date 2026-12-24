package actors

import (
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeExpiredKeys struct {
	idempotency.Store
	left  int
	calls int
	err   error
}

func (s *fakeExpiredKeys) DeleteExpired(limit int) (int, error) {
	s.calls++
	if s.err != nil {
		return 0, s.err
	}
	n := min(limit, s.left)
	s.left -= n
	return n, nil
}

func newIdempotencyCleaner(store *fakeExpiredKeys, idle config.IdleConfig) (*IdempotencyCleaner, *cleanerProcess) {
	process := &cleanerProcess{claimProcess: claimProcess{log: &claimLog{}}}
	actor := &IdempotencyCleaner{store: store, tracker: activity.NewTracker(&config.Config{Idle: idle})}
	actor.Process = process
	return actor, process
}

func TestIdempotencyCleaner_WorksThroughTheBacklogOncePerInterval(t *testing.T) {
	store := &fakeExpiredKeys{left: idempotencyCleanupBatchSize + 1}
	actor, process := newIdempotencyCleaner(store, config.IdleConfig{})

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, cleanupBatchMsg{}, process.scheduled, "a full batch is followed by another")
	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupBatchMsg{}))
	assert.Zero(t, store.left)
	assert.Equal(t, cleanupTickMsg{}, process.scheduled)

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, 2, store.calls, "the next cleanup waits for the interval")
}

func TestIdempotencyCleaner_KeepsRunningAfterAnError(t *testing.T) {
	store := &fakeExpiredKeys{err: errors.New("database not reachable")}
	actor, process := newIdempotencyCleaner(store, config.IdleConfig{})

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Equal(t, cleanupTickMsg{}, process.scheduled)
}

func TestIdempotencyCleaner_DoesNotWakeTheDatabase(t *testing.T) {
	store := &fakeExpiredKeys{}
	actor, _ := newIdempotencyCleaner(store, config.IdleConfig{After: time.Nanosecond, CheckInterval: time.Hour})
	time.Sleep(time.Millisecond)
	require.True(t, actor.tracker.SetIdle(true))

	require.NoError(t, actor.HandleMessage(gen.PID{}, cleanupTickMsg{}))
	assert.Zero(t, store.calls)
}

func TestNewIdempotencyCleanerFactory_OffForTheStoreInMemory(t *testing.T) {
	assert.Nil(t, NewIdempotencyCleanerFactory(idempotency.NewMemoryStore(t.Context()), nil).Factory)
	assert.NotNil(t, NewIdempotencyCleanerFactory(&fakeExpiredKeys{}, nil).Factory)
}
