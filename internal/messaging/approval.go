package messaging

import "github.com/open-source-cloud/fuse/pkg/workflow"

// ApprovalExpiredMessage tells a workflow that the deadline of an approval it waits on passed.
type ApprovalExpiredMessage struct {
	ExecID workflow.ExecID
}

// NewApprovalExpiredMessage creates the message for the node execution that asked.
func NewApprovalExpiredMessage(execID workflow.ExecID) Message {
	return Message{
		Type: ApprovalExpired,
		Args: ApprovalExpiredMessage{ExecID: execID},
	}
}
