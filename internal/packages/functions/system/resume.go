package system

import (
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ResumeFunctionID is the id of the function that answers workflows that wait for a key
const ResumeFunctionID = "resume"

// ResumeFullFunctionID is the full function ID for system/resume
const ResumeFullFunctionID = PackageID + "/" + ResumeFunctionID

// ResumeFunctionMetadata returns the metadata of the resume function
func ResumeFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "key", Type: "any", Required: true, Description: "The key that the waiting workflow gave to system/wait, such as 'phone:5541999999999'. Text or a number"},
				{Name: "data", Type: "any", Required: false, Description: "What system/wait returns in data. A value that is not an object comes in data.value"},
				{Name: "all", Type: "bool", Required: false, Default: false, Description: "Answer every workflow that waits for the key, not only the one that began to wait last"},
				{Name: "required", Type: "bool", Required: false, Default: false, Description: "Fail when no workflow waits for the key, so that the retry of the node tries again"},
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "resumed", Type: "bool", Description: "Whether a workflow was waiting and got the data"},
				{Name: "count", Type: "int", Description: "How many workflows got the data"},
				{Name: "workflowIds", Type: "[]string", Description: "The workflows that got the data"},
			},
			ConditionalOutput:      true,
			ConditionalOutputField: "resumed",
			Edges: []workflow.OutputEdgeMetadata{
				{Name: "resumed", ConditionalEdge: workflow.ConditionalEdgeMetadata{Value: true}},
				{Name: "nobody", ConditionalEdge: workflow.ConditionalEdgeMetadata{Value: false}},
			},
		},
	}
}

// ResumeFunction is a placeholder: the WorkflowHandler runs system/resume itself.
func ResumeFunction(_ *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	return workflow.NewFunctionResultSuccess(), nil
}
