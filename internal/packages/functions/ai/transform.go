package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// TransformFunctionID is the id of the ai/transform function.
const TransformFunctionID = "transform"

// ErrTransformInputRequired is returned when ai/transform gets no record.
var ErrTransformInputRequired = errors.New("ai/transform: input is required")

const transformSystemPrompt = "You transform a record into a target schema. Map, rename, convert and normalize " +
	"values so they fit the target fields and types. Keep the meaning of the data. If a target field cannot " +
	"be derived from the record and is optional, leave it out. Never make up values."

// TransformFunctionMetadata returns the metadata of ai/transform.
func TransformFunctionMetadata() workflow.FunctionMetadata {
	params := append([]workflow.ParameterSchema{
		{Name: "input", Type: "any", Required: true, Description: "The record to transform: an object, a list or text"},
		{Name: "outputSchema", Type: "array", Required: true, Description: "Target fields: a list of {name, type, description, required}. Types: string, int, float, bool, array, map, any. An object or array may list its own fields, an array of values names their type in items, and a text may have an enum or a format (date, date-time, decimal)"},
	}, commonDataParameters()...)
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: dataOutputMetadata("The record in the target schema"),
	}
}

func makeTransformFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		record, err := recordText(input.Get("input"))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		target, err := parseFieldList(input, "outputSchema")
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}

		return runDataFunction(execInfo, providers, usage, structuredCall{
			Function:    TransformFunctionID,
			Temperature: dataTemperatureFrom(input),
			Schema:      target,
			System:      systemPrompt(transformSystemPrompt, input),
			Contents:    userTurn("Record:\n" + record),
		})
	}
}

// recordText renders the record for the prompt: text as it is, anything else as JSON.
func recordText(v any) (string, error) {
	switch r := v.(type) {
	case nil:
		return "", ErrTransformInputRequired
	case string:
		if strings.TrimSpace(r) == "" {
			return "", ErrTransformInputRequired
		}
		return r, nil
	default:
		b, err := json.Marshal(r)
		if err != nil {
			return "", fmt.Errorf("ai/transform: input is not JSON-encodable: %w", err)
		}
		return string(b), nil
	}
}
