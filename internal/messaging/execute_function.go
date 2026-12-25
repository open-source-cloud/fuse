package messaging

import (
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ExecuteFunctionMessage defines a ExecuteFunction message
type ExecuteFunctionMessage struct {
	WorkflowID  workflow.ID     `json:"workflow_id"`
	ExecID      workflow.ExecID `json:"exec_id"`
	ThreadID    uint16          `json:"thread_id"`
	PackageID   string          `json:"package_id"`
	FunctionID  string          `json:"function_id"`
	Input       map[string]any  `json:"input"`
	Environment string          `json:"environment"`
	// SchemaID and SpendLimit say which spending limits apply to the function (ADR-0058).
	SchemaID   string                     `json:"schema_id"`
	SpendLimit *workflow.SpendLimitConfig `json:"spend_limit,omitempty"`
	// Retry, AgentTool and StepKey are as in workflow.ExecutionInfo.
	Retry     int    `json:"retry,omitempty"`
	AgentTool bool   `json:"agent_tool,omitempty"`
	StepKey   string `json:"step_key,omitempty"`
}

// ExecutingWorkflow is what a function needs to know about the workflow it runs in.
type ExecutingWorkflow struct {
	ID       workflow.ID
	SchemaID string
	// Environment is the workflow's resolution scope (ADR-0031), carried to the function so the
	// engine can resolve per-context capabilities.
	Environment string
	SpendLimit  *workflow.SpendLimitConfig
	// Retry, AgentTool and StepKey say what the function runs for, as in workflow.ExecutionInfo.
	Retry     int
	AgentTool bool
	StepKey   string
}

// NewExecuteFunctionMessage creates a new ExecuteFunction message.
// Pass a non-nil traceCarrier to propagate the calling span's context to the worker.
func NewExecuteFunctionMessage(wf ExecutingWorkflow, execAction *workflowactions.RunFunctionAction, traceCarrier map[string]string) Message {
	lastSlashIndex := strings.LastIndex(execAction.FunctionID, "/")

	return Message{
		Type:         ExecuteFunction,
		TraceCarrier: traceCarrier,
		Args: ExecuteFunctionMessage{
			WorkflowID:  wf.ID,
			ExecID:      execAction.FunctionExecID,
			ThreadID:    execAction.ThreadID,
			PackageID:   execAction.FunctionID[:lastSlashIndex],
			FunctionID:  execAction.FunctionID,
			Input:       execAction.Args,
			Environment: wf.Environment,
			SchemaID:    wf.SchemaID,
			SpendLimit:  wf.SpendLimit,
			Retry:       wf.Retry,
			AgentTool:   wf.AgentTool,
			StepKey:     wf.StepKey,
		},
	}
}

// ExecuteFunctionMessage helper function to cast from a generic Message type
func (m Message) ExecuteFunctionMessage() (ExecuteFunctionMessage, error) {
	if m.Type != ExecuteFunction {
		return ExecuteFunctionMessage{}, fmt.Errorf("message type %s is not ExecuteFunction", m.Type)
	}
	return m.Args.(ExecuteFunctionMessage), nil
}
