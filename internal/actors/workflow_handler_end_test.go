package actors

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/messaging"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

func TestWorkflowHandler_End_IsRecordedBeforeTheFinalState(t *testing.T) {
	tests := []struct {
		name string
		end  func(t *testing.T, h *WorkflowHandler)
		want internalworkflow.State
	}{
		{name: "error", want: internalworkflow.StateError, end: func(_ *testing.T, h *WorkflowHandler) { h.completeWithError("pay", "card refused") }},
		{name: "cancelled", want: internalworkflow.StateCancelled, end: func(t *testing.T, h *WorkflowHandler) {
			require.NoError(t, h.handleMsgCancelWorkflow(messaging.NewCancelWorkflowMessage(h.workflow.ID(), "test")))
		}},
		{name: "finished", want: internalworkflow.StateFinished, end: func(_ *testing.T, h *WorkflowHandler) {
			h.workflow.SetState(internalworkflow.StateFinished)
			h.sendWorkflowCompleted()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, failures, _ := startFailing(t, nil)
			ends := &notifierSpy{repo: failures.repo}
			h.runEndNotifier = ends

			tt.end(t, h)

			require.Len(t, ends.recorded, 1)
			assert.NotEqual(t, tt.want, ends.recorded[0].savedState)
			assert.Equal(t, 1, ends.delivered)
			assert.Equal(t, tt.want, h.workflow.State())
		})
	}
}
