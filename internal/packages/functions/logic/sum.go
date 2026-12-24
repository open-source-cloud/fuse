package logic

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// SumFunctionID is the id of the sum function
const SumFunctionID = "sum"

// SumFunctionMetadata returns the metadata of the sum function
func SumFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "values",
					Type:        "[]float64",
					Required:    true,
					Validations: nil,
					Description: "Values to sum",
					Default:     []int{},
				},
			},
			Edges: workflow.InputEdgeMetadata{
				Count:      0,
				Parameters: make([]workflow.ParameterSchema, 0),
			},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "sum",
					Type:        "float64",
					Validations: nil,
					Description: "Result of the sum",
					Default:     0,
				},
			},
			Edges: make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// SumFunction executes the sum function and returns the sum of the values
func SumFunction(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	sum := float64(0)
	values, err := execInfo.Input.GetFloat64Slice("values")
	if err != nil {
		return workflow.NewFunctionResultError(fmt.Errorf("logic/sum: %w", err))
	}

	for _, value := range values {
		sum += value
	}

	return workflow.NewFunctionResult(workflow.FunctionSuccess, map[string]any{"sum": sum}), nil
}
