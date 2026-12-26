package actors

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"ergo.services/ergo/gen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var errAway = fmt.Errorf("no answer: %w", repositories.ErrUnavailable)

// failingWrites answers the first writes of the journal with an error.
type failingWrites struct {
	repositories.JournalRepository
	err         error
	left, calls int
}

func (d *failingWrites) Append(id string, entries ...internalworkflow.JournalEntry) error {
	d.calls++
	if d.left > 0 {
		d.left--
		return d.err
	}
	return d.JournalRepository.Append(id, entries...)
}

// answeringClaims answers whether the workflow is of this node.
type answeringClaims struct {
	repositories.ClaimRepository
	owned bool
	calls int
}

func (c *answeringClaims) ClaimWorkflow(string, string) (bool, error) {
	c.calls++
	return c.owned, nil
}

func (c *answeringClaims) Heartbeat(string, string, int) error { return nil }

// handled runs what a message does, as HandleMessage would.
func handled(h *WorkflowHandler, act func()) {
	defer h.recoverLeft()
	act()
}

func TestWorkflowHandler_JournalNotStored(t *testing.T) {
	const always = 1 << 30
	tests := []struct {
		name  string
		err   error
		left  int
		lease time.Duration // 0: not in HA
		owned bool
		stop  bool

		stored  bool
		calls   int // 0: not checked
		restart bool
	}{
		{name: "the database comes back after an hour", err: errAway, left: 3600, stored: true},
		{name: "it comes back and the workflow is still ours", err: errAway, left: 100, lease: 30 * time.Second, owned: true, stored: true},
		{name: "it comes back and another replica has the workflow", err: errAway, left: 100, lease: 30 * time.Second},
		{name: "another instance wrote the journal", err: repositories.ErrJournalConflict, left: always, calls: 1},
		{name: "the entry is refused", err: assert.AnError, left: always, calls: 1, restart: true},
		{name: "the engine stops", err: errAway, left: always, stop: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Arrange
				handler, spy := newTerminalHandler(t)
				cfg := &config.Config{}
				cfg.HA.Enabled, cfg.HA.LeaseTimeout = tt.lease > 0, tt.lease
				handler.config, handler.tracker = cfg, activity.NewTracker(cfg)
				handler.tracker.HeartbeatSent()
				handler.silences = handler.tracker.Silences()
				handler.claimRepo = &answeringClaims{owned: tt.owned}
				journal := &failingWrites{JournalRepository: handler.journalRepo, err: tt.err, left: tt.left}
				handler.journalRepo = journal
				handler.workflow.Trigger()
				if tt.stop {
					time.AfterFunc(10*time.Second, handler.tracker.Stop)
				}

				// Act
				wentOn := false
				handled(handler, func() {
					handler.persistJournal()
					wentOn = true
				})

				// Assert
				assert.Equal(t, tt.stored, wentOn, "nothing may go on before the journal is stored")
				if tt.calls > 0 {
					assert.Equal(t, tt.calls, journal.calls)
				}
				stored, err := spy.journalRepo.LoadAll(handler.workflow.ID().String())
				require.NoError(t, err)
				assert.Equal(t, tt.stored, len(stored) > 0)
				var restart, ended bool
				for _, sent := range handler.Process.(*terminalProcess).sent {
					switch msg := sent.message.(type) {
					case admittedWorkflow:
						restart = msg.failure != ""
					case messaging.Message:
						ended = ended || msg.Type == messaging.WorkflowCompleted
					}
				}
				assert.Equal(t, !tt.stored, ended, "an instance that cannot store stops")
				assert.Equal(t, tt.restart, restart, "a refused result ends the workflow in error, in a new instance")
				assert.Empty(t, spy.state, "the state in the database stays as it was")
			})
		})
	}
}

func TestWorkflowHandler_KeepClaim_AsksOnlyAfterASilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange
		handler, _ := newTerminalHandler(t)
		cfg := &config.Config{}
		cfg.HA.Enabled, cfg.HA.LeaseTimeout = true, 30*time.Second
		handler.config, handler.tracker = cfg, activity.NewTracker(cfg)
		claims := &answeringClaims{owned: true}
		handler.claimRepo = claims
		handler.tracker.HeartbeatSent()
		handler.silences = handler.tracker.Silences()

		// Act and assert
		time.Sleep(10 * time.Second)
		require.NoError(t, handler.keepClaim())
		assert.Zero(t, claims.calls, "a node that is heard keeps its claims")

		time.Sleep(20 * time.Second)
		handler.tracker.HeartbeatSent() // the heartbeat is back before the workflow writes
		require.NoError(t, handler.keepClaim())
		assert.Equal(t, 1, claims.calls)

		require.NoError(t, handler.keepClaim())
		assert.Equal(t, 1, claims.calls, "one answer holds until the next silence")
	})
}

func TestWorkflowHandler_TakeAccepted_NeedsNoSecondClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange
		handler, _ := newTerminalHandler(t)
		cfg := &config.Config{}
		cfg.HA.Enabled, cfg.HA.LeaseTimeout = true, 30*time.Second
		handler.config, handler.tracker = cfg, activity.NewTracker(cfg)
		claims := &answeringClaims{owned: true}
		handler.claimRepo = claims
		handler.accepted = services.NewAcceptedWorkflows()
		handler.tracker.HeartbeatSent()
		handler.accepted.Keep(handler.workflow, time.Now())

		// Act and assert
		require.True(t, handler.takeAccepted(handler.workflow.ID()))
		require.NoError(t, handler.keepClaim())
		assert.Zero(t, claims.calls, "the trigger claimed it when it saved it")

		time.Sleep(20 * time.Second)
		handler.tracker.HeartbeatSent()
		require.NoError(t, handler.keepClaim())
		assert.Equal(t, 1, claims.calls, "a silence ends that claim too")
	})
}

func TestWorkflowSupervisor_StartAbsent_WaitsForTheSecondLook(t *testing.T) {
	// Arrange
	workflows := repositories.NewMemoryWorkflowRepository()
	open := internalworkflow.New(workflow.NewID(), subwfChildGraph(t), "default")
	open.SetState(internalworkflow.StateUntriggered)
	require.NoError(t, workflows.Save(open))
	cfg := &config.Config{}
	process := &retryProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	a := &WorkflowSupervisor{
		config: cfg, tracker: activity.NewTracker(cfg), workflowRepository: workflows,
		workflowActors: map[workflow.ID]gen.PID{"runs": {}},
		queuedTriggers: map[workflow.ID]struct{}{"queued": {}},
	}
	a.Process = process
	a.tracker.SetUnreadable("unreadable", true)
	ids := []string{open.ID().String(), "runs", "queued", "unreadable"}

	// Act and assert
	a.startAbsent(ids)
	assert.Equal(t, map[workflow.ID]struct{}{open.ID(): {}}, a.absent, "one that starts now has no instance yet")
	a.startAbsent(nil)
	assert.Empty(t, a.absent, "it ended between the looks")
}
