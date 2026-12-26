package repotest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

// Awakeables checks how an AwakeableRepository finds a wait by its key. newWorkflow stores a workflow of
// an environment and returns its id, and end stores that it failed. Without end, as in memory, a workflow
// closes its waits itself.
func Awakeables(t *testing.T, repo repositories.AwakeableRepository,
	newWorkflow func(t *testing.T, environment string) pkgworkflow.ID, end func(t *testing.T, id pkgworkflow.ID)) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	saved := 0
	save := func(t *testing.T, environment, key string, deadline time.Time) *workflow.Awakeable {
		t.Helper()
		saved++
		a := &workflow.Awakeable{
			ID: pkgworkflow.NewID().String(), WorkflowID: newWorkflow(t, environment), ExecID: pkgworkflow.NewExecID(1), ThreadID: 1,
			CreatedAt: now.Add(time.Duration(saved) * time.Second), DeadlineAt: deadline, Status: workflow.AwakeablePending,
			Key: key, Environment: environment, Filter: "data.ok",
		}
		if !deadline.IsZero() {
			a.Timeout = time.Hour
		}
		require.NoError(t, repo.Save(a))
		return a
	}
	ids := func(list []*workflow.Awakeable) []string {
		out := make([]string, 0, len(list))
		for _, a := range list {
			out = append(out, a.ID)
		}
		return out
	}

	t.Run("a wait is found by its key, newest first", func(t *testing.T) {
		first := save(t, "production", "order:1", time.Time{})
		second := save(t, "production", "order:1", now.Add(time.Hour))
		save(t, "production", "order:1", now.Add(-time.Hour)) // too late to answer
		save(t, "staging", "order:1", time.Time{})
		save(t, "production", "Order:1", time.Time{})
		save(t, "production", "", time.Time{})
		if ended := save(t, "production", "order:1", time.Time{}); end != nil {
			end(t, ended.WorkflowID)
		} else {
			require.NoError(t, repo.Close(ended.ID, workflow.AwakeableCancelled))
		}

		found, err := repo.FindWaiting("production", "order:1")

		require.NoError(t, err)
		require.Equal(t, []string{second.ID, first.ID}, ids(found))
		assert.Equal(t, "order:1", found[0].Key)
		assert.Equal(t, "production", found[0].Environment)
		assert.Equal(t, "data.ok", found[0].Filter)
		assert.Equal(t, second.WorkflowID, found[0].WorkflowID)
	})

	t.Run("a wait that ended is found by who resolved it", func(t *testing.T) {
		a := save(t, "production", "order:2", time.Time{})
		other := save(t, "production", "order:2", time.Time{})
		closed := save(t, "production", "order:2", time.Time{})
		require.NoError(t, repo.Resolve(a.ID, map[string]any{"ok": true}, "step-1"))
		require.ErrorIs(t, repo.Resolve(a.ID, map[string]any{"ok": false}, "step-2"), repositories.ErrAwakeableNotFound)
		require.NoError(t, repo.Resolve(other.ID, nil, ""))
		require.NoError(t, repo.Close(closed.ID, workflow.AwakeableCancelled))

		waiting, err := repo.FindWaiting("production", "order:2")
		require.NoError(t, err)
		resolved, err := repo.FindResolvedBy("production", "order:2", "step-1")
		require.NoError(t, err)
		elsewhere, err := repo.FindResolvedBy("staging", "order:2", "step-1")
		require.NoError(t, err)
		late, err := repo.FindResolvedBy("production", "order:2", "step-2")
		require.NoError(t, err)

		assert.Empty(t, waiting)
		assert.Equal(t, []string{a.ID}, ids(resolved))
		assert.Empty(t, elsewhere)
		assert.Empty(t, late)
		stored, err := repo.FindByID(a.ID)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"ok": true}, stored.Result, "not the data of the answer that came second")
	})
}
