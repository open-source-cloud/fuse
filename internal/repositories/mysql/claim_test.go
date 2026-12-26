package mysql_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/workflow"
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

func TestClaimRepository_CanIdleNeedsASingleNodeAndNoOpenWorkflow(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewClaimRepository(db, time.Hour)
	canIdle := func() bool {
		idle, err := repo.CanIdle("node-a")
		require.NoError(t, err)
		return idle
	}

	require.NoError(t, repo.Heartbeat("node-a", "10.0.0.1", 9090))
	assert.True(t, canIdle())

	require.NoError(t, repo.Heartbeat("node-b", "10.0.0.2", 9090))
	assert.False(t, canIdle(), "another node is registered")
	require.NoError(t, repo.RemoveNodes([]string{"node-b"}))
	assert.True(t, canIdle())

	saveWorkflow(t, db, objectstore.NewMemoryObjectStore(), "wf-open")
	_, err := db.Exec("UPDATE workflows SET state = 'sleeping' WHERE workflow_id = 'wf-open'")
	require.NoError(t, err)
	assert.False(t, canIdle(), "a workflow is open")
}

func TestClaimRepository_LeavesAFreshUnclaimedUntriggeredWorkflowAlone(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-new")
	_, err := db.Exec("UPDATE workflows SET state = 'untriggered' WHERE workflow_id = 'wf-new'")
	require.NoError(t, err)
	repo := mysql.NewClaimRepository(db, time.Hour)

	fresh, err := repo.ClaimWorkflows("node-b", 10)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE workflows SET created_at = NOW(6) - INTERVAL 2 HOUR WHERE workflow_id = 'wf-new'")
	require.NoError(t, err)
	old, err := repo.ClaimWorkflows("node-b", 10)
	require.NoError(t, err)

	assert.Empty(t, fresh, "the creating node is about to claim it")
	require.Len(t, old, 1)
	assert.Equal(t, "wf-new", old[0].WorkflowID)
}

func TestClaimRepository_ReclaimsItsOwnUntriggeredWorkflowAfterTheLease(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-lost")
	_, err := db.Exec("UPDATE workflows SET state = 'untriggered' WHERE workflow_id = 'wf-lost'")
	require.NoError(t, err)
	repo := mysql.NewClaimRepository(db, time.Hour)
	claimed, err := repo.ClaimWorkflow("node-a", "wf-lost")
	require.NoError(t, err)
	require.True(t, claimed)

	fresh, err := repo.ClaimWorkflows("node-a", 10)
	require.NoError(t, err)
	_, err = db.Exec("UPDATE workflows SET claimed_at = NOW(6) - INTERVAL 2 HOUR WHERE workflow_id = 'wf-lost'")
	require.NoError(t, err)
	stale, err := repo.ClaimWorkflows("node-a", 10)
	require.NoError(t, err)

	assert.Empty(t, fresh, "a fresh own claim is still being triggered")
	require.Len(t, stale, 1)
	assert.Equal(t, "wf-lost", stale[0].WorkflowID)
	assert.Equal(t, "untriggered", stale[0].State)
}

func TestClaimRepository_ALiveNodeKeepsAWorkflowThatOutlivesTheLease(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	saveWorkflow(t, db, store, "wf-long")
	repo := mysql.NewClaimRepository(db, time.Minute)
	require.NoError(t, repo.Heartbeat("node-a", "10.0.0.1", 9090))
	owned, err := repo.ClaimWorkflow("node-a", "wf-long")
	require.NoError(t, err)
	require.True(t, owned)
	_, err = db.Exec("UPDATE workflows SET claimed_at = NOW(6) - INTERVAL 1 HOUR WHERE workflow_id = 'wf-long'")
	require.NoError(t, err)

	sweptAlive, err := repo.ClaimWorkflows("node-b", 10)
	require.NoError(t, err)
	stolen, err := repo.ClaimWorkflow("node-b", "wf-long")
	require.NoError(t, err)
	_, err = db.Exec("UPDATE node_heartbeats SET last_seen = NOW(6) - INTERVAL 1 HOUR")
	require.NoError(t, err)
	sweptDead, err := repo.ClaimWorkflows("node-b", 10)
	require.NoError(t, err)

	assert.Empty(t, sweptAlive, "the owner still sends heartbeats")
	assert.False(t, stolen, "the owner still sends heartbeats")
	assert.Len(t, sweptDead, 1, "the owner is dead")
}

func TestWorkflowRepository_SaveOfAnEndedWorkflowFreesItsClaim(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	claims := mysql.NewClaimRepository(db, time.Hour)
	workflows := mysql.NewWorkflowRepository(db, store)
	for state, free := range map[workflow.State]bool{
		workflow.StateSleeping: false, workflow.StateFinished: true, workflow.StateError: true, workflow.StateCancelled: true,
	} {
		wf := saveWorkflow(t, db, store, "wf-"+state.String())
		owned, err := claims.ClaimWorkflow("node-a", wf.ID().String())
		require.NoError(t, err)
		require.True(t, owned)

		wf.SetState(state)
		require.NoError(t, workflows.Save(wf))

		taken, err := claims.ClaimWorkflow("node-b", wf.ID().String())
		require.NoError(t, err)
		assert.Equal(t, free, taken, state)
	}
}

func TestClaimRepository_LiveNodesAreTheRecentOnesWithAPort(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewClaimRepository(db, time.Hour)
	require.NoError(t, repo.Heartbeat("node-a", "10.0.0.1", 65000))
	require.NoError(t, repo.Heartbeat("node-b", "no-port", 0))

	live, err := repo.LiveNodes(time.Hour)
	require.NoError(t, err)
	time.Sleep(5 * time.Millisecond)
	late, err := repo.LiveNodes(time.Millisecond)
	require.NoError(t, err)

	assert.Equal(t, []repositories.NodeAddress{{Host: "10.0.0.1", Port: 65000}}, live)
	assert.Empty(t, late)
}

func TestClaimRepository_SweepReadsOnlyOpenWorkflows(t *testing.T) {
	const ended, open = 20_000, 5_000
	db := openTestDB(t)
	db.SetMaxOpenConns(1) // the counters below belong to one session
	seed := func(prefix, state, owner string, count int) {
		_, err := db.Exec(`
			INSERT INTO workflows (workflow_id, schema_id, state, claimed_by, claimed_at)
			WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			SELECT /*+ SET_VAR(cte_max_recursion_depth = 100000) */
			       CONCAT(?, i), 'schema', ?, NULLIF(?, ''), NOW(6) FROM n
		`, count, prefix, state, owner)
		require.NoError(t, err)
	}
	seed("ended-", "finished", "", ended)
	seed("open-", "running", "node-b", open)
	_, err := db.Exec(`ANALYZE TABLE workflows`)
	require.NoError(t, err)
	repo := mysql.NewClaimRepository(db, time.Hour)
	require.NoError(t, repo.Heartbeat("node-b", "10.0.0.2", 9090))

	before := rowsRead(t, db)
	claimed, err := repo.ClaimWorkflows("node-a", 10)
	require.NoError(t, err)

	assert.Empty(t, claimed)
	assert.Less(t, rowsRead(t, db)-before, ended)
}

// rowsRead returns how many rows the session has read from tables and indexes.
func rowsRead(t *testing.T, db *sql.DB) int {
	t.Helper()
	var total int
	require.NoError(t, db.QueryRow(`
		SELECT SUM(VARIABLE_VALUE) FROM performance_schema.session_status
		WHERE VARIABLE_NAME IN ('Handler_read_first', 'Handler_read_key', 'Handler_read_next', 'Handler_read_rnd_next')
	`).Scan(&total))
	return total
}
