package transport

import (
	"context"
	"errors"

	"github.com/open-source-cloud/fuse/internal/actors/actor"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	errNoWorkerTasks    = errors.New("transport: this engine keeps no steps for workers to take")
	errPullNotSupported = errors.New("transport: a worker takes this function when it can, which a synchronous call cannot wait for")
)

// WorkerTasks keeps the steps that workers take (ADR-0097).
type WorkerTasks interface {
	Enqueue(ctx context.Context, sender workertask.Sender, task *workertask.Task, input map[string]any) error
}

// PullFunctionTransport leaves a function for a worker to take. The result comes through the API.
type PullFunctionTransport struct {
	packageID  string
	functionID string
	tasks      WorkerTasks
}

// NewPullFunctionTransport creates the transport for one function of a package.
func NewPullFunctionTransport(packageID, functionID string, tasks WorkerTasks) FunctionTransport {
	return &PullFunctionTransport{packageID: packageID, functionID: functionID, tasks: tasks}
}

// Execute stores the step and returns at once.
func (t *PullFunctionTransport) Execute(handle actor.Handle, execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	if execInfo == nil {
		return workflow.FunctionResult{}, errNilExecutionInfo
	}
	if t.tasks == nil {
		return workflow.FunctionResult{}, errNoWorkerTasks
	}
	var input map[string]any
	if execInfo.Input != nil {
		input = execInfo.Input.Raw()
	}
	err := t.tasks.Enqueue(execInfo.Context(), handle, &workertask.Task{
		WorkflowID:   execInfo.WorkflowID,
		ExecID:       execInfo.ExecID,
		StepKey:      execInfo.StepKey,
		PackageID:    t.packageID,
		FunctionID:   t.functionID,
		Environment:  execInfo.Environment,
		Retry:        execInfo.Retry,
		AcceptsFiles: !execInfo.AgentTool,
	}, input)
	if err != nil {
		return workflow.FunctionResult{}, err
	}
	return workflow.NewFunctionResultAsync(), nil
}

// ExecuteSync fails: nobody knows when a worker takes the step.
func (t *PullFunctionTransport) ExecuteSync(*workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	return workflow.FunctionResult{}, errPullNotSupported
}
