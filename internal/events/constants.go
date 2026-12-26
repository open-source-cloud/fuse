package events

// Predefined event types for workflow lifecycle events
const (
	EventWorkflowTriggered = "workflow.triggered"
	EventWorkflowCompleted = "workflow.completed"
	EventWorkflowFailed    = "workflow.failed"
	EventWorkflowCancelled = "workflow.cancelled"
	// EventWorkflowEnded comes with each of the three above
	EventWorkflowEnded     = "workflow.ended"
	EventFunctionCompleted = "function.completed"
	EventFunctionFailed    = "function.failed"
)
