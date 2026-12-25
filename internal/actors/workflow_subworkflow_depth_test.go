package actors

import (
	"fmt"
	"testing"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A workflow that started itself and waited did so without end, more than a hundred times a second.
func TestSubWorkflow_startsItselfWithoutEnd_isRefused(t *testing.T) {
	tests := []struct {
		name       string
		above      int
		aboveAsync bool
		async      bool
		started    int
	}{
		{name: "nobody waits", started: 1},
		{name: "one below the limit", above: maxWaitingWorkflows - 1, started: 1},
		{name: "at the limit", above: maxWaitingWorkflows, started: 0},
		{name: "at the limit, and this one does not wait", above: maxWaitingWorkflows, async: true, started: 1},
		{name: "a long row in which nobody waits", above: maxWaitingWorkflows + 5, aboveAsync: true, started: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := startAgentFlow(t)
			child := f.handler.workflow.ID()
			for i := range tt.above {
				parent := workflow.ID(fmt.Sprintf("above-%d", i))
				require.NoError(t, f.workflows.SaveSubWorkflowRef(&internalworkflow.SubWorkflowRef{
					ParentWorkflowID: parent, ChildWorkflowID: child, Async: tt.aboveAsync,
				}))
				child = parent
			}

			f.handler.handleSubWorkflowAction(&workflowactions.RunSubWorkflowAction{
				ParentWorkflowID: f.handler.workflow.ID(), ParentExecID: workflow.NewExecID(0),
				SchemaID: subwfChildSchemaID, Async: tt.async,
			})

			assert.Len(t, f.triggered(), tt.started)
			if tt.started == 0 {
				assert.Equal(t, internalworkflow.StateError, f.handler.workflow.State())
			}
		})
	}
}
