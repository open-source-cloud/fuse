package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestClaimRepository_ClaimsAreExclusiveUntilTheLeaseExpires(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-c1")
	saveWorkflow(t, db, store, "wf-c2")
	repo := mysql.NewClaimRepository(db, time.Hour)

	claimed, err := repo.ClaimWorkflows("node-a", 10)
	require.NoError(t, err)
	again, err := repo.ClaimWorkflows("node-b", 10)
	require.NoError(t, err)
	ownReclaim, err := repo.ClaimWorkflow("node-a", "wf-c1")
	require.NoError(t, err)
	stolen, err := repo.ClaimWorkflow("node-b", "wf-c1")
	require.NoError(t, err)

	assert.Len(t, claimed, 2)
	assert.Empty(t, again)
	assert.True(t, ownReclaim)
	assert.False(t, stolen)

	expired := mysql.NewClaimRepository(db, time.Nanosecond)
	time.Sleep(5 * time.Millisecond)
	taken, err := expired.ClaimWorkflows("node-b", 1)
	require.NoError(t, err)
	assert.Len(t, taken, 1)
}

func TestClaimRepository_HeartbeatsAndStaleNodes(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-h")
	repo := mysql.NewClaimRepository(db, time.Hour)

	require.NoError(t, repo.Heartbeat("node-a", "10.0.0.1", 9090))
	require.NoError(t, repo.Heartbeat("node-a", "10.0.0.2", 9091))
	_, err := repo.ClaimWorkflows("node-a", 10)
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)
	stale, err := repo.FindStaleNodes(time.Millisecond)
	require.NoError(t, err)
	released, err := repo.ReassignFromStaleNodes(stale)
	require.NoError(t, err)

	assert.Equal(t, []string{"node-a"}, stale)
	assert.Equal(t, 1, released)
	require.NoError(t, repo.ReleaseWorkflows("node-a"))
}
