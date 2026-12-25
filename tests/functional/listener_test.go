//go:build functional

package functional_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// Only an open workflow that no node owns is announced: nodes act on nothing else.
func TestPostgresListener_AnnouncesReleasedWorkflowsOnly(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	workflows := postgres.NewWorkflowRepository(pool, store)
	graphs := postgres.NewGraphRepository(pool, store)
	seed := pkgwf.NewID().String()
	pgEnsureWorkflow(workflows, graphs)(t, seed)
	stored, err := workflows.Get(seed)
	require.NoError(t, err)
	listener, err := postgres.NewPgListener(t.Context(), os.Getenv("DB_POSTGRES_DSN"))
	require.NoError(t, err)
	notices := make(chan postgres.WorkflowNotification, 100)
	go func() { _ = listener.Listen(t.Context(), notices) }()
	time.Sleep(200 * time.Millisecond) // until it listens
	node := "node-" + pkgwf.NewID().String()

	wf := workflow.New(pkgwf.NewID(), stored.Graph(), "default")
	require.NoError(t, workflows.Create(wf))
	owned, err := postgres.NewClaimRepository(pool, time.Minute).ClaimWorkflow(node, wf.ID().String())
	require.NoError(t, err)
	require.True(t, owned)
	wf.SetState(workflow.StateRunning)
	require.NoError(t, workflows.Save(wf))
	require.NoError(t, postgres.NewClaimRepository(pool, time.Minute).ReleaseWorkflows(node))
	wf.SetState(workflow.StateFinished)
	require.NoError(t, workflows.Save(wf))

	select {
	case notice := <-notices:
		assert.Equal(t, postgres.WorkflowNotification{WorkflowID: wf.ID().String(), State: "running"}, notice)
	case <-time.After(5 * time.Second):
		t.Fatal("the release was not announced")
	}
	time.Sleep(200 * time.Millisecond)
	assert.Empty(t, notices)
}
