package system

import (
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// StartFunctionID start function ID
const StartFunctionID = "start"

// StartFullFunctionID is the full function ID for system/start
const StartFullFunctionID = PackageID + "/" + StartFunctionID

// StartFunctionMetadata returns the metadata of the start function
func StartFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport:  transport.Internal,
		Repeatable: true,
		Input:      workflow.InputMetadata{Parameters: []workflow.ParameterSchema{}},
		Output:     workflow.OutputMetadata{Parameters: []workflow.ParameterSchema{}},
	}
}

// StartFunction begins a workflow and does nothing else. The steps after it read the trigger input from
// it, as from any first step.
func StartFunction(_ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	return workflow.NewFunctionResultSuccess(), nil
}
