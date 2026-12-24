package repotest

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Failures checks a FailureRepository. newWorkflow stores a workflow and returns its id.
func Failures(t *testing.T, repo repositories.FailureRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	create := func(t *testing.T) *failure.Failure {
		t.Helper()
		f := &failure.Failure{
			WorkflowID: newWorkflow(t), NodeID: "pay", Error: "sem conexão\nline 2", FailedAt: now,
			Notices: []failure.Notice{
				{Position: 0, Channel: "email", Status: failure.StatusPending, NextAttemptAt: now},
				{Position: 1, Channel: "webhook", Status: failure.StatusPending, NextAttemptAt: now.Add(time.Minute)},
			},
		}
		created, err := repo.Create(f)
		require.NoError(t, err)
		require.True(t, created)
		return f
	}
	find := func(t *testing.T, id workflow.ID) *failure.Failure {
		t.Helper()
		f, err := repo.FindByWorkflow(id.String())
		require.NoError(t, err)
		f.FailedAt = f.FailedAt.UTC()
		for i := range f.Notices {
			f.Notices[i].NextAttemptAt = f.Notices[i].NextAttemptAt.UTC()
		}
		return f
	}

	t.Run("stores a failure once per workflow", func(t *testing.T) {
		f := create(t)
		assert.Equal(t, f, find(t, f.WorkflowID))

		again := f.Clone()
		again.Error = "other"
		created, err := repo.Create(again)
		require.NoError(t, err)
		assert.False(t, created)
		assert.Equal(t, f, find(t, f.WorkflowID))
	})

	t.Run("unknown workflow", func(t *testing.T) {
		_, err := repo.FindByWorkflow(workflow.NewID().String())
		assert.ErrorIs(t, err, repositories.ErrFailureNotFound)
	})

	t.Run("a due notice is claimed by one caller", func(t *testing.T) {
		id := create(t).WorkflowID.String()
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				ok, err := repo.Claim(id, 0, now, now.Add(time.Hour))
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		assert.EqualValues(t, 1, wins.Load())

		early, err := repo.Claim(id, 1, now, now.Add(time.Hour))
		require.NoError(t, err)
		assert.False(t, early, "a notice that is not due yet")

		again, err := repo.Claim(id, 0, now.Add(time.Hour), now.Add(2*time.Hour))
		require.NoError(t, err)
		assert.True(t, again, "the node that had it did not finish in time")
		assert.Equal(t, 2, find(t, workflow.ID(id)).Notices[0].Attempts)
	})

	t.Run("a finished notice is no longer pending", func(t *testing.T) {
		f := create(t)
		sent := f.Notices[0]
		sent.Status, sent.SentAt = failure.StatusSent, &now
		require.NoError(t, repo.Update(f.WorkflowID.String(), sent))
		retry := f.Notices[1]
		retry.Error, retry.NextAttemptAt = "refused", now.Add(-time.Hour)
		require.NoError(t, repo.Update(f.WorkflowID.String(), retry))

		got := find(t, f.WorkflowID)
		assert.Equal(t, failure.StatusSent, got.Notices[0].Status)
		require.NotNil(t, got.Notices[0].SentAt)
		assert.True(t, now.Equal(*got.Notices[0].SentAt))
		assert.Equal(t, "refused", got.Notices[1].Error)

		ok, err := repo.Claim(f.WorkflowID.String(), 0, now.Add(time.Hour), now.Add(2*time.Hour))
		require.NoError(t, err)
		assert.False(t, ok)

		pending, err := repo.FindPending(1000)
		require.NoError(t, err)
		var mine []int
		for _, p := range pending {
			if p.WorkflowID == f.WorkflowID {
				mine = append(mine, p.Position)
			}
		}
		assert.Equal(t, []int{1}, mine)
		first, err := repo.FindPending(1)
		require.NoError(t, err)
		require.Len(t, first, 1)
		assert.Equal(t, f.WorkflowID, first[0].WorkflowID, "the most urgent one comes first")
	})
}
