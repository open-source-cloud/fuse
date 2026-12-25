package messaging

import (
	"fmt"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// CancelWorkflowMessage defines a CancelWorkflow message
type CancelWorkflowMessage struct {
	WorkflowID workflow.ID
	Reason     string
	// SkipUndo leaves what the finished steps did as it is (ADR-0095)
	SkipUndo bool
}

// NewCancelWorkflowMessage creates a new CancelWorkflow message
func NewCancelWorkflowMessage(workflowID workflow.ID, reason string) Message {
	return Message{
		Type: CancelWorkflow,
		Args: CancelWorkflowMessage{
			WorkflowID: workflowID,
			Reason:     reason,
		},
	}
}

// NewCancelWithoutUndoMessage creates a CancelWorkflow message that undoes no step, and stops a workflow
// that is undoing its steps.
func NewCancelWithoutUndoMessage(workflowID workflow.ID, reason string) Message {
	return Message{
		Type: CancelWorkflow,
		Args: CancelWorkflowMessage{WorkflowID: workflowID, Reason: reason, SkipUndo: true},
	}
}

// CancelWorkflowMessage helper func to cast from a generic Message type
func (m Message) CancelWorkflowMessage() (CancelWorkflowMessage, error) {
	if m.Type != CancelWorkflow {
		return CancelWorkflowMessage{}, fmt.Errorf("message type %s is not CancelWorkflow", m.Type)
	}
	return m.Args.(CancelWorkflowMessage), nil
}
