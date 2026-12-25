// Package messaging defines typed messages exchanged between workflow actors.
package messaging

// MessageType defines the MessageType type
type MessageType string

const (
	// TriggerWorkflow message type
	TriggerWorkflow MessageType = "workflow:trigger"
	// ExecuteFunction message type
	ExecuteFunction MessageType = "function:execute"
	// FunctionResult message type
	FunctionResult MessageType = "function:result"
	// AsyncFunctionResult message type
	AsyncFunctionResult MessageType = "function:async:result"
	// WorkflowCompleted message type
	WorkflowCompleted MessageType = "workflow:completed"
	// RecoverWorkflows message type - triggers startup recovery of in-progress workflows
	RecoverWorkflows MessageType = "workflow:recover"
	// Timeout message type - execution timeout for a single node
	Timeout MessageType = "execution:timeout"
	// WorkflowTimeout message type - total workflow execution timeout
	WorkflowTimeout MessageType = "workflow:timeout"
	// ApprovalExpired message type - the deadline of a human approval passed
	ApprovalExpired MessageType = "approval:expired"
	// CancelWorkflow message type - cancel a running workflow
	CancelWorkflow MessageType = "workflow:cancel"
	// SleepWakeUp message type - wake up a sleeping workflow
	SleepWakeUp MessageType = "workflow:sleep:wakeup"
	// AwakeableResolvedMsg message type - an awakeable has been resolved
	AwakeableResolvedMsg MessageType = "workflow:awakeable:resolved"
	// SubWorkflowCompleted message type - a sub-workflow has completed
	SubWorkflowCompleted MessageType = "workflow:subworkflow:completed"
	// RetryNode message type - manually retry a specific failed node
	RetryNode MessageType = "workflow:retry-node"
	// RunReplays tells the replay runner that there may be a new batch of replays
	RunReplays MessageType = "replays:run"
	// ScheduleChanged message type - a schedule was paused, resumed or got a backfill
	ScheduleChanged MessageType = "schedule:changed"
	// AgentWaitDue message type - a slow tool call of an agent may have an outcome
	AgentWaitDue MessageType = "workflow:agent:wait-due"
)

// Message defines the basic Message
type Message struct {
	Type MessageType
	Args any
	// TraceCarrier carries W3C TraceContext headers across actor message boundaries.
	// Populated by the sender via tracing.Provider.InjectCarrier; extracted by the receiver.
	TraceCarrier map[string]string
}
