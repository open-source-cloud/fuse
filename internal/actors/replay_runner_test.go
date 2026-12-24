package actors

import (
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

type replayProcess struct {
	claimProcess
	next time.Duration
	sent []string
}

func (p *replayProcess) SendAfter(_ any, _ any, after time.Duration) (gen.CancelFunc, error) {
	p.next = after
	return func() bool { return true }, nil
}

func (p *replayProcess) Send(_ any, message any) error {
	trigger, err := message.(messaging.Message).TriggerWorkflowMessage()
	if err == nil {
		p.sent = append(p.sent, trigger.WorkflowID.String())
	}
	return err
}

// replayStarter skips the source "gone" and fails on "down".
type replayStarter struct{ services.ReplayService }

func (replayStarter) StartItem(_ repositories.ReplayBatch, item repositories.ReplayItem) (*services.Replay, error) {
	switch item.SourceWorkflowID {
	case "gone":
		return nil, nil
	case "down":
		return nil, errors.New("store is down")
	}
	return &services.Replay{SchemaID: "test"}, nil
}

func newReplayRunner(t *testing.T, idle config.IdleConfig, sourceIDs ...string) (*ReplayRunner, *replayProcess, repositories.ReplayRepository) {
	t.Helper()
	repo := repositories.NewMemoryReplayRepository(repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryJournalRepository())
	if len(sourceIDs) > 0 {
		require.NoError(t, repo.CreateBatch(repositories.ReplayBatch{ID: "batch"}, sourceIDs))
	}
	process := &replayProcess{claimProcess: claimProcess{log: &claimLog{}}}
	actor := &ReplayRunner{maxRunning: 3, repo: repo, replays: replayStarter{}, tracker: activity.NewTracker(&config.Config{Idle: idle})}
	actor.Process = process
	return actor, process, repo
}

func TestReplayRunner_StartsUpToTheLimit(t *testing.T) {
	actor, process, repo := newReplayRunner(t, config.IdleConfig{}, "gone", "down", "ok", "later")

	require.NoError(t, actor.HandleMessage(gen.PID{}, replayTickMsg{}))

	items, err := repo.FindBatchItems("batch", 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{items[2].WorkflowID}, process.sent, "a skipped or failed one starts nothing")
	assert.Equal(t, repositories.ReplayItemPending, items[3].State)
	assert.Equal(t, replayTick, process.next)
}

func TestReplayRunner_LooksLessOftenWithoutABatch(t *testing.T) {
	actor, process, _ := newReplayRunner(t, config.IdleConfig{})
	require.NoError(t, actor.HandleMessage(gen.PID{}, replayTickMsg{}))
	assert.Equal(t, replayIdleTick, process.next)
}

func TestReplayRunner_ANewBatchDoesNotWaitForTheTick(t *testing.T) {
	actor, process, _ := newReplayRunner(t, config.IdleConfig{}, "ok")
	require.NoError(t, actor.HandleMessage(gen.PID{}, messaging.Message{Type: messaging.RunReplays}))
	assert.Len(t, process.sent, 1)
	assert.Zero(t, process.next, "the tick in progress goes on")
}

func TestReplayRunner_DoesNotWakeTheDatabase(t *testing.T) {
	actor, process, _ := newReplayRunner(t, config.IdleConfig{After: time.Nanosecond, CheckInterval: time.Hour}, "ok")
	actor.lastLook = time.Now()
	time.Sleep(time.Millisecond)
	require.True(t, actor.tracker.SetIdle(true))
	require.NoError(t, actor.HandleMessage(gen.PID{}, replayTickMsg{}))
	assert.Empty(t, process.sent)
}
