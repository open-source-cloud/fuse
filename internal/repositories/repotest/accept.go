package repotest

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// Accept checks that a workflow and the input it was accepted with are saved together. graph is
// already saved.
func Accept(t *testing.T, workflows repositories.WorkflowRepository, journals repositories.JournalRepository, graph *workflow.Graph) {
	t.Helper()
	id := pkgwf.NewID()
	input := map[string]any{"orderId": "42"}
	wf := workflow.New(id, graph, "staging")
	wf.Accept(input)

	require.NoError(t, workflows.Create(wf))
	loser := workflow.New(id, graph, "staging")
	loser.Accept(input)
	require.ErrorIs(t, workflows.Create(loser), repositories.ErrWorkflowExists)

	saved, err := workflows.Get(id.String())
	require.NoError(t, err)
	assert.Equal(t, workflow.StateUntriggered, saved.State())
	assert.Equal(t, "staging", saved.Environment())
	entries, err := journals.LoadAll(id.String())
	require.NoError(t, err)
	require.Len(t, entries, 1, "the losing duplicate adds nothing")
	got, accepted := workflow.AcceptedInput(entries)
	assert.True(t, accepted)
	assert.Equal(t, input, got)
	steps, err := journals.LoadSteps(id.String())
	require.NoError(t, err)
	require.Len(t, steps, 1)
	assert.Equal(t, entries[0].Sequence, steps[0].Sequence)
	assert.Equal(t, entries[0].Type, steps[0].Type)
	assert.Nil(t, steps[0].Input, "it does not read the object store")
	assert.Empty(t, wf.Journal().NewEntries(), "the first step continues the saved journal")
}

// AcceptOnce checks that one of several nodes that save the same workflow at the same time wins.
func AcceptOnce(t *testing.T, workflows repositories.WorkflowRepository, journals repositories.JournalRepository, graph *workflow.Graph) {
	t.Helper()
	id := pkgwf.NewID()
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			wf := workflow.New(id, graph, "staging")
			wf.Accept(map[string]any{"date": "2026-12-24"})
			errs[i] = workflows.Create(wf)
		})
	}
	wg.Wait()

	saved := 0
	for _, err := range errs {
		if err == nil {
			saved++
			continue
		}
		require.ErrorIs(t, err, repositories.ErrWorkflowExists)
	}
	assert.Equal(t, 1, saved)
	entries, err := journals.LoadAll(id.String())
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}
