package repotest

import (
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
	assert.Empty(t, wf.Journal().NewEntries(), "the first step continues the saved journal")
}
