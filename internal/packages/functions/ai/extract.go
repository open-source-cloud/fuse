package ai

import (
	"errors"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// ExtractFunctionID is the id of the ai/extract function.
const ExtractFunctionID = "extract"

// ErrExtractTwoTargets is returned when ai/extract gets both a field list and a JSON Schema.
var ErrExtractTwoTargets = errors.New("ai/extract: set fields or schema, not both")

// ErrExtractInputRequired is returned when ai/extract gets no text.
var ErrExtractInputRequired = errors.New("ai/extract: input is required")

const extractSystemPrompt = "You extract structured data from text. Fill each field only with information " +
	"found in the text, converted to the field's type. If the text has no value for an optional field, " +
	"leave the field out. Never guess or make up a value."

// ExtractFunctionMetadata returns the metadata of ai/extract.
func ExtractFunctionMetadata() workflow.FunctionMetadata {
	params := append([]workflow.ParameterSchema{
		{Name: "input", Type: "string", Required: true, Description: "Text to extract fields from"},
		{Name: "fields", Type: "array", Required: false, Description: "Fields to extract: a list of {name, type, description, required}. Types: string, int, float, bool, array, map, any. An object or array may list its own fields, an array of values names their type in items, and a text may have an enum or a format (date, date-time, decimal). Required unless schema is set"},
		{Name: "schema", Type: "map", Required: false, Description: "JSON Schema of the output, an object schema, instead of fields"},
	}, commonDataParameters()...)
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: dataOutputMetadata("The extracted fields; optional fields the text does not contain are absent"),
	}
}

func makeExtractFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		text := input.GetStr("input")
		if strings.TrimSpace(text) == "" {
			return workflow.NewFunctionResultError(ErrExtractInputRequired)
		}
		fields, schema, err := extractTarget(input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}

		return runDataFunction(execInfo, providers, usage, structuredCall{
			Function:    ExtractFunctionID,
			Temperature: dataTemperatureFrom(input),
			Schema:      fields,
			JSONSchema:  schema,
			System:      systemPrompt(extractSystemPrompt, input),
			Contents:    userTurn("Text:\n" + text),
		})
	}
}

// extractTarget reads what to extract: a field list, or a JSON Schema for nested output.
func extractTarget(input *workflow.FunctionInput) ([]field, *outputJSONSchema, error) {
	raw := input.Get("schema")
	if raw == nil {
		fields, err := parseFieldList(input, "fields")
		return fields, nil, err
	}
	if len(input.GetAnySliceOrDefault("fields", nil)) > 0 {
		return nil, nil, ErrExtractTwoTargets
	}
	schema, err := parseObjectSchema(raw)
	return nil, schema, err
}
