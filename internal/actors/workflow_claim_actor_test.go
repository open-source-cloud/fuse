package actors

import (
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeClaimRepo struct {
	repositories.MemoryClaimRepository
	calls   int
	beats   int
	alone   bool
	stale   []string
	removed []string
}

func (r *fakeClaimRepo) ClaimWorkflows(string, int) ([]repositories.ClaimedWorkflow, error) {
	r.calls++
	return nil, nil
}

func (r *fakeClaimRepo) Heartbeat(string, string, int) error {
	r.beats++
	return nil
}

func (r *fakeClaimRepo) CanIdle(string) (bool, error) { return r.alone, nil }

func (r *fakeClaimRepo) FindStaleNodes(time.Duration) ([]string, error) { return r.stale, nil }

func (r *fakeClaimRepo) RemoveNodes(ids []string) error {
	r.removed = append(r.removed, ids...)
	return nil
}

type claimLog struct {
	gen.Log
	warnings int
}

func (l *claimLog) Info(string, ...any)    {}
func (l *claimLog) Error(string, ...any)   {}
func (l *claimLog) Warning(string, ...any) { l.warnings++ }

type claimProcess struct {
	gen.Process
	log *claimLog
}

func (p *claimProcess) Log() gen.Log { return p.log }
func (p *claimProcess) PID() gen.PID { return gen.PID{} }
func (p *claimProcess) SendAfter(any, any, time.Duration) (gen.CancelFunc, error) {
	return func() bool { return true }, nil
}

func newClaimActor(repo *fakeClaimRepo) (*WorkflowClaimActor, *claimLog) {
	cfg := &config.Config{
		HA: config.HAConfig{
			Enabled: true, NodeID: "node-1",
			HeartbeatInterval: time.Hour, ClaimSweepInterval: time.Millisecond, LeaseTimeout: 3 * time.Hour,
		},
		Idle: config.IdleConfig{After: time.Nanosecond, CheckInterval: time.Hour},
	}
	log := &claimLog{}
	actor := &WorkflowClaimActor{config: cfg, claimRepo: repo, tracker: activity.NewTracker(cfg), warned: map[string]struct{}{}}
	actor.Process = &claimProcess{log: log}
	time.Sleep(time.Millisecond)
	return actor, log
}

func claimTicks(t *testing.T, a *WorkflowClaimActor, n int) {
	t.Helper()
	for range n {
		require.NoError(t, a.HandleMessage(gen.PID{}, claimTickMsg{}))
	}
}

func TestWorkflowClaimActor_StopsPollingWhenIdle(t *testing.T) {
	repo := &fakeClaimRepo{alone: true}
	actor, _ := newClaimActor(repo)

	claimTicks(t, actor, 5)
	assert.Equal(t, 1, repo.calls, "the round that finds nothing to do is the last one")

	actor.tracker.Touch()
	claimTicks(t, actor, 1)
	assert.Equal(t, 2, repo.calls, "activity brings the rounds back")
}

func TestWorkflowClaimActor_KeepsPollingWhenItMayBeNeeded(t *testing.T) {
	t.Run("another node or an open workflow exists", func(t *testing.T) {
		repo := &fakeClaimRepo{alone: false}
		actor, _ := newClaimActor(repo)
		claimTicks(t, actor, 5)
		assert.Equal(t, 5, repo.calls)
	})
	t.Run("a workflow waits on this node", func(t *testing.T) {
		repo := &fakeClaimRepo{alone: true}
		actor, _ := newClaimActor(repo)
		actor.tracker.WorkflowStarted()
		claimTicks(t, actor, 5)
		assert.Equal(t, 5, repo.calls)
	})
}

func TestWorkflowClaimActor_FollowsTheHeartbeatInterval(t *testing.T) {
	repo := &fakeClaimRepo{}
	actor, _ := newClaimActor(repo)

	claimTicks(t, actor, 5)

	assert.Equal(t, 1, repo.beats)
}

func TestWorkflowClaimActor_ReportsAStaleNodeOnceAndForgetsIt(t *testing.T) {
	repo := &fakeClaimRepo{stale: []string{"node-old"}}
	actor, log := newClaimActor(repo)

	claimTicks(t, actor, 3)

	assert.Equal(t, 1, log.warnings)
	assert.Contains(t, repo.removed, "node-old")
}
