// Package repotest holds tests that every implementation of a repository must pass.
package repotest

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Approvals checks an ApprovalRepository. newWorkflow stores a workflow and returns its id.
func Approvals(t *testing.T, repo repositories.ApprovalRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	create := func(t *testing.T) *approval.Approval {
		t.Helper()
		a := &approval.Approval{
			ID: workflow.NewID().String(), WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1),
			Title: "Pagar João", Message: "R$ 10,00\nhoje", Language: approval.LanguagePortuguese, FailOnReject: true,
			Status: approval.StatusPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
			Recipients: []approval.Recipient{
				{Position: 0, Channel: approval.ChannelEmail, Address: "ana@example.com", Name: "Ana"},
				{Position: 1, Channel: approval.ChannelWhatsApp, Address: "5541999999999"},
			},
		}
		created, err := repo.Create(a)
		require.NoError(t, err)
		require.True(t, created)
		return a
	}
	reload := func(t *testing.T, a *approval.Approval) *approval.Approval {
		t.Helper()
		got, err := repo.FindByExec(a.WorkflowID.String(), a.ExecID.String())
		require.NoError(t, err)
		return got
	}

	t.Run("create and find", func(t *testing.T) {
		a := create(t)

		assert.Equal(t, a, reload(t, a))
		list, err := repo.FindByWorkflow(a.WorkflowID.String())
		require.NoError(t, err)
		assert.Equal(t, []*approval.Approval{a}, list)
		_, err = repo.FindByExec(a.WorkflowID.String(), "other")
		assert.ErrorIs(t, err, repositories.ErrApprovalNotFound)
	})

	t.Run("one approval per node execution", func(t *testing.T) {
		a := create(t)
		again := a.Clone()
		again.ID = workflow.NewID().String()
		again.Title = "changed"

		created, err := repo.Create(again)

		require.NoError(t, err)
		assert.False(t, created)
		assert.Equal(t, a, reload(t, a))
	})

	t.Run("a new token replaces the old one", func(t *testing.T) {
		a := create(t)
		_, first := approval.NewToken()
		_, second := approval.NewToken()
		require.NoError(t, repo.SetToken(a.ID, 1, first))
		require.NoError(t, repo.SetToken(a.ID, 1, second))

		_, _, err := repo.FindByTokenHash(first)
		assert.ErrorIs(t, err, repositories.ErrApprovalNotFound)
		got, position, err := repo.FindByTokenHash(second)
		require.NoError(t, err)
		assert.Equal(t, a.ID, got.ID)
		assert.Equal(t, 1, position)
		assert.Len(t, got.Recipients, 2)
	})

	t.Run("an empty hash finds nothing", func(t *testing.T) {
		create(t)

		_, _, err := repo.FindByTokenHash("")

		assert.ErrorIs(t, err, repositories.ErrApprovalNotFound)
	})

	t.Run("delivery", func(t *testing.T) {
		a := create(t)
		require.NoError(t, repo.RecordDelivery(a.ID, 0, nil, "mailbox full"))
		assert.Equal(t, "mailbox full", reload(t, a).Recipients[0].Error)

		require.NoError(t, repo.RecordDelivery(a.ID, 0, &now, ""))

		got := reload(t, a).Recipients[0]
		assert.Equal(t, &now, got.NotifiedAt)
		assert.Empty(t, got.Error)
	})

	t.Run("only one of many answers wins", func(t *testing.T) {
		a := create(t)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				status := approval.StatusApproved
				if i%2 == 1 {
					status = approval.StatusRejected
				}
				ok, err := repo.Decide(a.ID, i%2, status, "ok", now)
				assert.NoError(t, err)
				if ok {
					wins.Add(1)
				}
			})
		}
		wg.Wait()

		assert.Equal(t, int32(1), wins.Load())
		got := reload(t, a)
		assert.NotEqual(t, approval.StatusPending, got.Status)
		assert.Equal(t, &now, got.DecidedAt)
		assert.Equal(t, "ok", got.Comment)
		require.NotNil(t, got.DecidedBy)
		assert.Equal(t, got.Status == approval.StatusRejected, *got.DecidedBy == 1)
	})

	t.Run("no answer after the deadline", func(t *testing.T) {
		a := create(t)

		ok, err := repo.Decide(a.ID, 0, approval.StatusApproved, "", a.ExpiresAt)

		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, approval.StatusPending, reload(t, a).Status)
	})

	t.Run("expires only after the deadline and only when pending", func(t *testing.T) {
		a := create(t)
		early, err := repo.Expire(a.ID, a.ExpiresAt.Add(-time.Second))
		require.NoError(t, err)
		assert.False(t, early)

		onTime, err := repo.Expire(a.ID, a.ExpiresAt)
		require.NoError(t, err)
		assert.True(t, onTime)
		assert.Equal(t, approval.StatusExpired, reload(t, a).Status)

		answered := create(t)
		_, err = repo.Decide(answered.ID, 0, approval.StatusApproved, "", now)
		require.NoError(t, err)
		late, err := repo.Expire(answered.ID, answered.ExpiresAt)
		require.NoError(t, err)
		assert.False(t, late)
	})
}
