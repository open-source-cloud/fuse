//go:build functional

package functional_test

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/signals"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostgresSignalRepository(t *testing.T) {
	pool := setupTestPool(t)
	ctx := context.Background()
	reset := func(t *testing.T) {
		t.Helper()
		_, err := pool.Exec(ctx, `TRUNCATE TABLE workflow_signals, workflows CASCADE`)
		require.NoError(t, err)
	}
	repo := postgres.NewSignalRepository(pool)
	wfRepo := postgres.NewWorkflowRepository(pool, testObjectStore())
	graphRepo := postgres.NewGraphRepository(pool, testObjectStore())

	seedWorkflow := func(t *testing.T, state internalworkflow.State, claimedBy string) workflow.ID {
		t.Helper()
		wf := newTestWorkflow(t)
		wf.SetState(state)
		require.NoError(t, graphRepo.Save(wf.Graph()))
		require.NoError(t, wfRepo.Save(wf))
		if claimedBy != "" {
			_, err := pool.Exec(ctx, `UPDATE workflows SET claimed_by = $1 WHERE workflow_id = $2`, claimedBy, wf.ID().String())
			require.NoError(t, err)
		}
		return wf.ID()
	}
	newSignal := func(t *testing.T, wfID workflow.ID, awakeableID string) *signals.Signal {
		t.Helper()
		sig, err := signals.NewAwakeableResolved(wfID, awakeableID, workflow.NewExecID(1), 1, map[string]any{"ok": true})
		require.NoError(t, err)
		return sig
	}

	t.Run("Enqueue deduplicates by key", func(t *testing.T) {
		reset(t)
		wfID := seedWorkflow(t, internalworkflow.StateSleeping, "")

		inserted, err := repo.Enqueue(newSignal(t, wfID, "awk-1"))
		require.NoError(t, err)
		assert.True(t, inserted)
		inserted, err = repo.Enqueue(newSignal(t, wfID, "awk-1"))
		require.NoError(t, err)
		assert.False(t, inserted)
	})

	t.Run("Claim is exclusive and Release puts the signal back", func(t *testing.T) {
		reset(t)
		wfID := seedWorkflow(t, internalworkflow.StateSleeping, "")
		sig := newSignal(t, wfID, "awk-2")
		_, err := repo.Enqueue(sig)
		require.NoError(t, err)

		first, err := repo.Claim(sig.ID)
		require.NoError(t, err)
		second, err := repo.Claim(sig.ID)
		require.NoError(t, err)
		assert.True(t, first)
		assert.False(t, second)

		require.NoError(t, repo.Release(sig.ID))
		pending, err := repo.ClaimPending("", 10)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, sig.Key, pending[0].Key)
		assert.Equal(t, wfID, pending[0].WorkflowID)
		_, err = pending[0].Message()
		assert.NoError(t, err, "a claimed signal decodes back into its message")
	})

	t.Run("ClaimPending filters by the node that owns the workflow", func(t *testing.T) {
		reset(t)
		mine := seedWorkflow(t, internalworkflow.StateSleeping, "node-A")
		theirs := seedWorkflow(t, internalworkflow.StateSleeping, "node-B")
		_, err := repo.Enqueue(newSignal(t, mine, "awk-mine"))
		require.NoError(t, err)
		_, err = repo.Enqueue(newSignal(t, theirs, "awk-theirs"))
		require.NoError(t, err)

		pending, err := repo.ClaimPending("node-A", 10)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, "awakeable:awk-mine", pending[0].Key)
	})

	t.Run("DropForEndedWorkflows drops signals nothing can consume", func(t *testing.T) {
		reset(t)
		ended := seedWorkflow(t, internalworkflow.StateFinished, "")
		waiting := seedWorkflow(t, internalworkflow.StateSleeping, "")
		_, err := repo.Enqueue(newSignal(t, ended, "awk-ended"))
		require.NoError(t, err)
		_, err = repo.Enqueue(newSignal(t, waiting, "awk-waiting"))
		require.NoError(t, err)

		dropped, err := repo.DropForEndedWorkflows()
		require.NoError(t, err)
		assert.Equal(t, 1, dropped)
		pending, err := repo.ClaimPending("", 10)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, "awakeable:awk-waiting", pending[0].Key)
	})
}
