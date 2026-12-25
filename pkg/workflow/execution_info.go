package workflow

import "context"

// NewExecutionInfo creates a new ExecutionInfo to pass to an executable function
func NewExecutionInfo(workflowID ID, execID ExecID, environment string, input *FunctionInput) *ExecutionInfo {
	return &ExecutionInfo{
		WorkflowID:  workflowID,
		ExecID:      execID,
		Environment: environment,
		StepKey:     execID.String(),
		Input:       input,
	}
}

// ExecutionInfo contains the execution context info for a workflow when executing a Function
type ExecutionInfo struct {
	WorkflowID ID
	ExecID     ExecID
	// Environment is the resolution scope (ADR-0031) of the running workflow. It lets the engine
	// resolve per-context capabilities (e.g. LLM provider keys) without the function touching the
	// secret store; it is scope data, not a secret.
	Environment string
	// SchemaID is the schema of the running workflow. The engine sets it for the functions of a
	// workflow; it is empty when a function runs outside of one.
	SchemaID string
	// Retry counts how many times the step failed before this try.
	Retry int
	// AgentTool is true when an agent asked for the call, and not a node of the workflow.
	AgentTool bool
	// StepKey is the same each time this step of this execution runs: after an error, after a restart, or
	// on another replica. A step can run again although it already did its work, so a function that changes
	// something outside sends the key along, or checks whether it did the work for this key before.
	StepKey string
	Input   *FunctionInput
	Finish  func(FunctionOutput)

	ctx context.Context
}

// WithContext sets the context the function runs in and returns the same ExecutionInfo.
// The engine sets it to the node's span context, so function code can start child spans
// and propagate traceparent on outbound calls.
func (e *ExecutionInfo) WithContext(ctx context.Context) *ExecutionInfo {
	e.ctx = ctx
	return e
}

// Context returns the context the function runs in. It carries the node's trace span and is
// never cancelled by the engine; derive a context with a deadline for outbound calls.
// It returns context.Background() when no context was set.
func (e *ExecutionInfo) Context() context.Context {
	if e == nil || e.ctx == nil {
		return context.Background()
	}
	return e.ctx
}
