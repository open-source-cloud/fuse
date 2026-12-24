package workflow_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Error edges are for failures, and a condition on a node's only edge still counts.
func TestNext_FollowsOnlyTheEdgesThatApply(t *testing.T) {
	when := func(value any) *internalworkflow.EdgeCondition {
		return &internalworkflow.EdgeCondition{Name: "when", Value: value}
	}
	tests := []struct {
		name  string
		edges []*internalworkflow.EdgeSchema
		want  []string
	}{
		{
			name: "success skips the error edge",
			edges: []*internalworkflow.EdgeSchema{
				{ID: "ok", From: "check", To: "a"},
				{ID: "err", From: "check", To: "b", OnError: true},
			},
			want: []string{"fn/a"},
		},
		{
			name:  "success with only an error edge ends the thread",
			edges: []*internalworkflow.EdgeSchema{{ID: "err", From: "check", To: "b", OnError: true}},
		},
		{
			name:  "lone conditional edge that matches",
			edges: []*internalworkflow.EdgeSchema{{ID: "yes", From: "check", To: "a", Conditional: when(true)}},
			want:  []string{"fn/a"},
		},
		{
			name:  "lone conditional edge that does not match",
			edges: []*internalworkflow.EdgeSchema{{ID: "no", From: "check", To: "a", Conditional: when(false)}},
		},
		{
			name: "conditional edges next to an error edge",
			edges: []*internalworkflow.EdgeSchema{
				{ID: "yes", From: "check", To: "a", Conditional: when(true)},
				{ID: "no", From: "check", To: "b", Conditional: when(false)},
				{ID: "err", From: "check", To: "b", OnError: true},
			},
			want: []string{"fn/a"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			nodes := []*internalworkflow.NodeSchema{{ID: "check", Function: "fn/check"}}
			added := map[string]bool{}
			for _, e := range tt.edges {
				if !added[e.To] {
					added[e.To] = true
					nodes = append(nodes, &internalworkflow.NodeSchema{ID: e.To, Function: "fn/" + e.To})
				}
			}
			graph, err := internalworkflow.NewGraph(&internalworkflow.GraphSchema{
				ID: "routing", Name: "Edge routing", Nodes: nodes, Edges: tt.edges,
			})
			require.NoError(t, err)
			require.NoError(t, graph.UpdateNodeMetadata("check", &packages.FunctionMetadata{
				Output: packages.FunctionOutputMetadata{ConditionalOutput: true, ConditionalOutputField: "ok"},
			}))
			wf := internalworkflow.New(workflow.NewID(), graph, "default")
			start, ok := wf.Trigger().(*workflowactions.RunFunctionAction)
			require.True(t, ok)
			wf.SetResultFor(start.FunctionExecID, &workflow.FunctionResult{
				Output: workflow.NewFunctionSuccessOutput(map[string]any{"ok": true}),
			})

			// Act
			action := wf.Next(start.ThreadID)

			// Assert
			assert.Equal(t, tt.want, functionIDs(action))
			if tt.want == nil {
				assert.True(t, wf.AllThreadsFinished())
			}
		})
	}
}

func functionIDs(action workflowactions.Action) []string {
	switch a := action.(type) {
	case *workflowactions.RunFunctionAction:
		return []string{a.FunctionID}
	case *workflowactions.RunParallelFunctionsAction:
		var ids []string
		for _, run := range a.Actions {
			ids = append(ids, run.FunctionID)
		}
		return ids
	default:
		return nil
	}
}
