package postgres

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newOutputTestWorkflow(t *testing.T) *workflow.Workflow {
	t.Helper()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	return workflow.New(pkgwf.NewID(), graph, "default")
}

func TestWorkflowRepository_RestoreOutput(t *testing.T) {
	ctx := context.Background()
	stored := []byte(`{"n1":{"answer":42}}`)
	key := workflowOutputKey("wf-1")
	missing := "workflows/missing/output.json"

	tests := []struct {
		name   string
		stored repositories.StoredPayload
		want   map[string]any
	}{
		{name: "loads the stored output", stored: repositories.StoredPayload{Key: &key}, want: map[string]any{"n1": map[string]any{"answer": float64(42)}}},
		{name: "no ref leaves output empty", stored: repositories.StoredPayload{}, want: map[string]any{}},
		{name: "loads the output kept in the row", stored: repositories.StoredPayload{Row: []byte(`{"n1":{"answer":7}}`), Key: &missing}, want: map[string]any{"n1": map[string]any{"answer": float64(7)}}},
		{name: "missing object leaves output empty", stored: repositories.StoredPayload{Key: &missing}, want: map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := objectstore.NewMemoryObjectStore()
			require.NoError(t, store.Put(ctx, key, stored))
			repo := &WorkflowRepository{store: store}
			wf := newOutputTestWorkflow(t)

			// Act
			err := repo.restoreOutput(ctx, wf, tt.stored)

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.want, wf.AggregatedOutputSnapshot())
		})
	}
}

func TestWorkflowRepository_RestoreOutput_CorruptObject(t *testing.T) {
	// Arrange
	ctx := context.Background()
	store := objectstore.NewMemoryObjectStore()
	key := workflowOutputKey("wf-1")
	require.NoError(t, store.Put(ctx, key, []byte("not json")))
	repo := &WorkflowRepository{store: store}

	// Act
	err := repo.restoreOutput(ctx, newOutputTestWorkflow(t), repositories.StoredPayload{Key: &key})

	// Assert
	assert.Error(t, err)
}
