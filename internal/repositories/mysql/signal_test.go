package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func newTestSignal(t *testing.T, workflowID, awakeableID string) *signals.Signal {
	t.Helper()
	sig, err := signals.NewAwakeableResolved(pkgwf.ID(workflowID), awakeableID, "exec-1", 0, map[string]any{"ok": true})
	require.NoError(t, err)
	return sig
}

func TestSignalRepository_EnqueueIsIdempotentByKey(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewSignalRepository(db)
	first := newTestSignal(t, "wf-s1", "aw-1")
	duplicate := newTestSignal(t, "wf-s1", "aw-1")

	stored, err := repo.Enqueue(first)
	require.NoError(t, err)
	again, err := repo.Enqueue(duplicate)
	require.NoError(t, err)

	assert.True(t, stored)
	assert.NotZero(t, first.ID)
	assert.False(t, again)
}

func TestSignalRepository_ClaimAndRelease(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewSignalRepository(db)
	sig := newTestSignal(t, "wf-s1", "aw-1")
	_, err := repo.Enqueue(sig)
	require.NoError(t, err)

	claimed, err := repo.Claim(sig.ID)
	require.NoError(t, err)
	claimedAgain, err := repo.Claim(sig.ID)
	require.NoError(t, err)
	require.NoError(t, repo.Release(sig.ID))
	pending, err := repo.ClaimPending("", 10)
	require.NoError(t, err)
	drained, err := repo.ClaimPending("", 10)
	require.NoError(t, err)

	assert.True(t, claimed)
	assert.False(t, claimedAgain, "a claimed signal is not claimed twice")
	require.Len(t, pending, 1)
	assert.Equal(t, sig.Key, pending[0].Key)
	assert.Equal(t, sig.WorkflowID, pending[0].WorkflowID)
	assert.Equal(t, sig.Kind, pending[0].Kind)
	assert.JSONEq(t, string(sig.Payload), string(pending[0].Payload))
	assert.Empty(t, drained)
}

func TestSignalRepository_ClaimPendingFiltersByOwner(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-owned")
	saveWorkflow(t, db, store, "wf-other")
	claimed, err := mysql.NewClaimRepository(db, 0).ClaimWorkflow("node-a", "wf-owned")
	require.NoError(t, err)
	require.True(t, claimed)
	repo := mysql.NewSignalRepository(db)
	for _, sig := range []*signals.Signal{newTestSignal(t, "wf-owned", "aw-1"), newTestSignal(t, "wf-other", "aw-2")} {
		_, err = repo.Enqueue(sig)
		require.NoError(t, err)
	}

	mine, err := repo.ClaimPending("node-a", 10)
	require.NoError(t, err)
	rest, err := repo.ClaimPending("", 10)
	require.NoError(t, err)

	require.Len(t, mine, 1)
	assert.Equal(t, pkgwf.ID("wf-owned"), mine[0].WorkflowID)
	require.Len(t, rest, 1)
	assert.Equal(t, pkgwf.ID("wf-other"), rest[0].WorkflowID)
}

func TestSignalRepository_DropForEndedWorkflows(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	ended := saveWorkflow(t, db, store, "wf-ended")
	saveWorkflow(t, db, store, "wf-live")
	ended.SetState(workflow.StateFinished)
	require.NoError(t, mysql.NewWorkflowRepository(db, store).Save(ended))
	repo := mysql.NewSignalRepository(db)
	for _, sig := range []*signals.Signal{newTestSignal(t, "wf-ended", "aw-1"), newTestSignal(t, "wf-live", "aw-2")} {
		_, err := repo.Enqueue(sig)
		require.NoError(t, err)
	}

	dropped, err := repo.DropForEndedWorkflows()
	require.NoError(t, err)
	pending, err := repo.ClaimPending("", 10)
	require.NoError(t, err)

	assert.Equal(t, 1, dropped)
	require.Len(t, pending, 1)
	assert.Equal(t, pkgwf.ID("wf-live"), pending[0].WorkflowID)
}
