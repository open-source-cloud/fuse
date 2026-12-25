//go:build functional

package functional_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Note: ClaimRepository has no memory contract test because the memory implementation
// is a no-op stub (all methods return nil/empty). The real logic only exists in PostgreSQL.

func contractTestClaimRepository(
	t *testing.T,
	newClaimRepo func() repositories.ClaimRepository,
	wfRepo repositories.WorkflowRepository,
	graphRepo repositories.GraphRepository,
	pool *pgxpool.Pool,
	reset func(),
) {
	t.Helper()

	// seedWorkflows creates n workflows in the given state and returns their IDs.
	seedWorkflows := func(t *testing.T, n int, state internalworkflow.State) []string {
		t.Helper()
		ids := make([]string, n)
		for i := range n {
			wf := newTestWorkflow(t)
			wf.SetState(state)
			require.NoError(t, graphRepo.Save(wf.Graph()))
			require.NoError(t, wfRepo.Save(wf))
			ids[i] = wf.ID().String()
		}
		return ids
	}

	t.Run("Heartbeat upserts node record without error", func(t *testing.T) {
		reset()
		repo := newClaimRepo()

		require.NoError(t, repo.Heartbeat("node-hb-1", "10.0.0.1", 9090))
		// Second call should upsert without error
		require.NoError(t, repo.Heartbeat("node-hb-1", "10.0.0.2", 9091))
	})

	t.Run("Save of an ended workflow frees its claim", func(t *testing.T) {
		for state, free := range map[internalworkflow.State]bool{
			internalworkflow.StateSleeping: false, internalworkflow.StateFinished: true,
			internalworkflow.StateError: true, internalworkflow.StateCancelled: true,
		} {
			reset()
			repo := newClaimRepo()
			wf := newTestWorkflow(t)
			wf.SetState(internalworkflow.StateRunning)
			require.NoError(t, graphRepo.Save(wf.Graph()))
			require.NoError(t, wfRepo.Save(wf))
			owned, err := repo.ClaimWorkflow("node-a", wf.ID().String())
			require.NoError(t, err)
			require.True(t, owned)

			wf.SetState(state)
			require.NoError(t, wfRepo.Save(wf))

			taken, err := repo.ClaimWorkflow("node-b", wf.ID().String())
			require.NoError(t, err)
			assert.Equal(t, free, taken, state)
		}
	})

	t.Run("LiveNodes returns the recent nodes with a port", func(t *testing.T) {
		reset()
		_, err := pool.Exec(context.Background(), `DELETE FROM node_heartbeats`)
		require.NoError(t, err)
		repo := newClaimRepo()
		require.NoError(t, repo.Heartbeat("node-a", "10.0.0.1", 65000))
		require.NoError(t, repo.Heartbeat("node-b", "no-port", 0))

		live, err := repo.LiveNodes(time.Hour)
		require.NoError(t, err)
		time.Sleep(5 * time.Millisecond)
		late, err := repo.LiveNodes(time.Millisecond)
		require.NoError(t, err)

		assert.Equal(t, []repositories.NodeAddress{{Host: "10.0.0.1", Port: 65000}}, live)
		assert.Empty(t, late)
	})

	t.Run("CanIdle needs a single node and no open workflow", func(t *testing.T) {
		reset()
		_, err := pool.Exec(context.Background(), `DELETE FROM node_heartbeats`)
		require.NoError(t, err)
		repo := newClaimRepo()
		canIdle := func() bool {
			idle, idleErr := repo.CanIdle("node-idle")
			require.NoError(t, idleErr)
			return idle
		}

		require.NoError(t, repo.Heartbeat("node-idle", "10.0.0.1", 9090))
		seedWorkflows(t, 1, internalworkflow.StateFinished)
		assert.True(t, canIdle())

		require.NoError(t, repo.Heartbeat("node-other", "10.0.0.2", 9090))
		assert.False(t, canIdle(), "another node is registered")
		require.NoError(t, repo.RemoveNodes([]string{"node-other"}))
		assert.True(t, canIdle())

		seedWorkflows(t, 1, internalworkflow.StateSleeping)
		assert.False(t, canIdle(), "a workflow is open")
	})

	// backdate moves created_at and claimed_at of the given workflows past the lease timeout.
	backdate := func(t *testing.T, ids []string) {
		t.Helper()
		_, err := pool.Exec(context.Background(),
			`UPDATE workflows SET created_at = NOW() - INTERVAL '1 hour', claimed_at = NOW() - INTERVAL '1 hour'
			 WHERE workflow_id = ANY($1)`, ids)
		require.NoError(t, err)
	}

	t.Run("ClaimWorkflows claims unclaimed workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		backdate(t, seedWorkflows(t, 3, internalworkflow.StateUntriggered))

		claimed, err := repo.ClaimWorkflows("node-A", 2)
		require.NoError(t, err)
		assert.Len(t, claimed, 2)

		// Remaining 1 should be claimable
		claimed2, err := repo.ClaimWorkflows("node-A", 5)
		require.NoError(t, err)
		assert.Len(t, claimed2, 1)
	})

	t.Run("ClaimWorkflows skips already-claimed workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		seedWorkflows(t, 2, internalworkflow.StateRunning)

		claimed, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		assert.Len(t, claimed, 2)

		// Same node re-claiming should get 0 (already claimed by node-A, lease not expired)
		claimed2, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		assert.Empty(t, claimed2)
	})

	t.Run("ClaimWorkflows leaves a freshly created untriggered workflow to its creator", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		ids := seedWorkflows(t, 1, internalworkflow.StateUntriggered)

		claimed, err := repo.ClaimWorkflows("node-B", 10)
		require.NoError(t, err)
		assert.Empty(t, claimed, "another node must not take a workflow its creator is about to claim")

		owned, err := repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		assert.True(t, owned, "the creating node must still be able to claim it")
	})

	t.Run("ClaimWorkflows re-claims this node's own stranded untriggered workflow after the lease", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		ids := seedWorkflows(t, 1, internalworkflow.StateUntriggered)
		owned, err := repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		require.True(t, owned)

		fresh, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		assert.Empty(t, fresh, "a fresh own claim is not stranded yet")

		backdate(t, ids)
		stranded, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		require.Len(t, stranded, 1)
		assert.Equal(t, ids[0], stranded[0].WorkflowID)
	})

	t.Run("ClaimWorkflows does not re-claim this node's own running workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		ids := seedWorkflows(t, 1, internalworkflow.StateRunning)
		owned, err := repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		require.True(t, owned)
		backdate(t, ids)

		claimed, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		assert.Empty(t, claimed)
	})

	t.Run("ClaimWorkflows ignores finished workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		seedWorkflows(t, 2, internalworkflow.StateFinished)

		claimed, err := repo.ClaimWorkflows("node-A", 10)
		require.NoError(t, err)
		assert.Empty(t, claimed)
	})

	t.Run("ClaimWorkflow claims a specific workflow, is idempotent for the owner, and blocks others", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		ids := seedWorkflows(t, 1, internalworkflow.StateUntriggered)

		// The owning node claims it.
		owned, err := repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		assert.True(t, owned)

		// Re-claiming by the same node is idempotent.
		owned, err = repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		assert.True(t, owned)

		// Another live node cannot steal it (its lease has not expired).
		owned, err = repo.ClaimWorkflow("node-B", ids[0])
		require.NoError(t, err)
		assert.False(t, owned)
	})

	t.Run("a live node keeps a workflow that outlives the lease, a dead one loses it", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		ids := seedWorkflows(t, 1, internalworkflow.StateSleeping)
		require.NoError(t, repo.Heartbeat("node-A", "10.0.0.1", 9090))
		owned, err := repo.ClaimWorkflow("node-A", ids[0])
		require.NoError(t, err)
		require.True(t, owned)
		backdate(t, ids)

		swept, err := repo.ClaimWorkflows("node-B", 10)
		require.NoError(t, err)
		assert.Empty(t, swept, "the owner still sends heartbeats")
		owned, err = repo.ClaimWorkflow("node-B", ids[0])
		require.NoError(t, err)
		assert.False(t, owned, "the owner still sends heartbeats")

		_, err = pool.Exec(context.Background(), `UPDATE node_heartbeats SET last_seen = NOW() - INTERVAL '1 hour'`)
		require.NoError(t, err)
		swept, err = repo.ClaimWorkflows("node-B", 10)
		require.NoError(t, err)
		assert.Len(t, swept, 1, "the owner is dead")
	})

	t.Run("ReleaseWorkflows releases all claims for a node", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		seedWorkflows(t, 3, internalworkflow.StateRunning)

		_, err := repo.ClaimWorkflows("node-A", 3)
		require.NoError(t, err)

		require.NoError(t, repo.ReleaseWorkflows("node-A"))

		// Another node should now be able to claim them
		claimed, err := repo.ClaimWorkflows("node-B", 10)
		require.NoError(t, err)
		assert.Len(t, claimed, 3)
	})

	t.Run("FindStaleNodes returns nodes with old heartbeats", func(t *testing.T) {
		reset()
		repo := newClaimRepo()

		// Fresh heartbeat
		require.NoError(t, repo.Heartbeat("node-fresh", "10.0.0.1", 9090))

		// Insert a stale heartbeat directly via SQL
		_, err := pool.Exec(context.Background(),
			`INSERT INTO node_heartbeats (node_id, host, port, started_at, last_seen)
			 VALUES ($1, $2, $3, NOW() - INTERVAL '2 hours', NOW() - INTERVAL '2 hours')`,
			"node-stale", "10.0.0.2", 9091)
		require.NoError(t, err)

		stale, err := repo.FindStaleNodes(30 * time.Second)
		require.NoError(t, err)
		assert.Contains(t, stale, "node-stale")
		assert.NotContains(t, stale, "node-fresh")
	})

	t.Run("ReassignFromStaleNodes releases stale node workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()
		seedWorkflows(t, 2, internalworkflow.StateRunning)

		// Claim by stale node
		_, err := repo.ClaimWorkflows("node-stale", 2)
		require.NoError(t, err)

		count, err := repo.ReassignFromStaleNodes([]string{"node-stale"})
		require.NoError(t, err)
		assert.Equal(t, 2, count)

		// Workflows should now be claimable by another node
		claimed, err := repo.ClaimWorkflows("node-healthy", 10)
		require.NoError(t, err)
		assert.Len(t, claimed, 2)
	})

	t.Run("ReassignFromStaleNodes with empty list returns 0", func(t *testing.T) {
		repo := newClaimRepo()
		count, err := repo.ReassignFromStaleNodes([]string{})
		require.NoError(t, err)
		assert.Equal(t, 0, count)
	})

	t.Run("ReassignFromStaleNodes ignores finished workflows", func(t *testing.T) {
		reset()
		repo := newClaimRepo()

		// Create finished workflows and manually set claimed_by
		seedWorkflows(t, 2, internalworkflow.StateFinished)
		_, err := pool.Exec(context.Background(),
			fmt.Sprintf(`UPDATE workflows SET claimed_by = 'node-dead', claimed_at = NOW()`))
		require.NoError(t, err)

		count, err := repo.ReassignFromStaleNodes([]string{"node-dead"})
		require.NoError(t, err)
		assert.Equal(t, 0, count)
	})
}
