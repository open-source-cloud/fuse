package messaging

import (
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AgentWaitDueMessage tells a workflow to look again at a slow tool call of one of its agents.
type AgentWaitDueMessage struct {
	ExecID workflow.ExecID
	// Every is the pause before the look after this one, for calls that are looked at repeatedly.
	Every time.Duration
}

// NewAgentWaitDueMessage creates the message for the execution id of the call.
func NewAgentWaitDueMessage(execID workflow.ExecID, every time.Duration) Message {
	return Message{
		Type: AgentWaitDue,
		Args: AgentWaitDueMessage{ExecID: execID, Every: every},
	}
}
