package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// Data functions (ai/extract, ai/transform) turn text or records into typed objects on top of
// structured output (ADR-0030). They share input parsing, the async run and the output shape.

// errSchemaInvalid is wrapped by parseFieldList when a field list is malformed.
var errSchemaInvalid = errors.New("invalid field list")

// dataTemperature is the default sampling temperature of data functions: data work wants the
// same answer for the same input.
const dataTemperature float32 = 0

// defaultFieldType is the type of a field that does not name one.
const defaultFieldType = "string"

// fieldTypes are the field types a data function accepts.
var fieldTypes = map[string]bool{
	defaultFieldType: true, "int": true, "float": true, "bool": true, "array": true, "map": true, "object": true, "any": true,
}

// commonDataParameters are the provider, model and temperature inputs of every data function.
func commonDataParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{Name: "instructions", Type: "string", Required: false, Description: "Extra rules for the model, added to the system prompt"},
		{Name: "provider", Type: "string", Required: false, Description: "Provider registry key. Defaults to the configured default provider"},
		{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
		{Name: "temperature", Type: "float", Required: false, Default: 0, Description: "Sampling temperature. Defaults to 0 so the same input gives the same output"},
	}
}

// dataOutputMetadata is the output of every data function.
func dataOutputMetadata(description string) workflow.OutputMetadata {
	return workflow.OutputMetadata{
		Parameters: []workflow.ParameterSchema{
			{Name: "output", Type: "map", Required: true, Description: description},
			{Name: "usage", Type: "map", Required: false, Description: "Token usage: promptTokens, completionTokens, totalTokens"},
		},
		Edges: []workflow.OutputEdgeMetadata{},
	}
}

// parseFieldList reads a list of ParameterSchema-shaped objects ({name, type, description,
// required}) from input[key]. Unlike parseOutputSchema it reports what is wrong, because the
// list is the whole point of the node.
func parseFieldList(input *workflow.FunctionInput, key string) ([]workflow.ParameterSchema, error) {
	raw := input.GetAnySliceOrDefault(key, nil)
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: %s must be a non-empty list of fields", errSchemaInvalid, key)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errSchemaInvalid, key, err)
	}
	var fields []workflow.ParameterSchema
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errSchemaInvalid, key, err)
	}
	seen := make(map[string]bool, len(fields))
	for i := range fields {
		f := &fields[i]
		f.Name = strings.TrimSpace(f.Name)
		if f.Name == "" {
			return nil, fmt.Errorf("%w: %s[%d] has no name", errSchemaInvalid, key, i)
		}
		if seen[f.Name] {
			return nil, fmt.Errorf("%w: %s has field %q twice", errSchemaInvalid, key, f.Name)
		}
		seen[f.Name] = true
		if f.Type == "" {
			f.Type = defaultFieldType
		}
		if !fieldTypes[f.Type] {
			return nil, fmt.Errorf("%w: field %q has unknown type %q", errSchemaInvalid, f.Name, f.Type)
		}
	}
	return fields, nil
}

// dataTemperatureFrom returns the temperature input, or dataTemperature when it is not set.
func dataTemperatureFrom(input *workflow.FunctionInput) *float32 {
	if t := optionalTemperature(input); t != nil {
		return t
	}
	t := dataTemperature
	return &t
}

// systemPrompt joins the function's base prompt with the node's optional instructions.
func systemPrompt(base string, input *workflow.FunctionInput) string {
	if extra := strings.TrimSpace(input.GetStr("instructions")); extra != "" {
		return base + "\n\nAdditional instructions:\n" + extra
	}
	return base
}

// runDataFunction opens the model for the workflow's environment (so per-environment keys from
// secrets or credentials apply, ADR-0031) and runs the structured call off the worker pool,
// finishing the node with {output, usage}.
func runDataFunction(execInfo *workflow.ExecutionInfo, providers llm.Registry, usage UsageRecorder, call structuredCall) (workflow.FunctionResult, error) {
	providerName := execInfo.Input.GetStr("provider")
	go func() {
		ctx, cancel := context.WithTimeout(execInfo.Context(), chatTimeout)
		defer cancel()

		m, err := openModel(ctx, providers, usage, call.Function, execInfo.Environment, providerName, call.Model)
		if err != nil {
			execInfo.Finish(errorOutput(err.Error()))
			return
		}

		obj, err := runStructured(ctx, m, call)
		if err != nil {
			log.Error().Err(err).Str("function", call.Function).Str("provider", m.provider).Msg("ai structured call failed")
			execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{
				"error": fmt.Sprintf("ai/%s: %s", call.Function, err),
				"usage": usageMap(m.usage()),
			}))
			return
		}
		execInfo.Finish(outputWithUsage(dropNulls(obj), m.usage()))
	}()
	return workflow.NewFunctionResultAsync(), nil
}

// outputWithUsage builds the {output, usage} result ai functions share.
func outputWithUsage(output any, u llm.Usage) workflow.FunctionOutput {
	return workflow.NewFunctionSuccessOutput(map[string]any{"output": output, "usage": usageMap(u)})
}

// errorOutput builds a terminal error output.
func errorOutput(msg string) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": msg})
}

func usageMap(u llm.Usage) map[string]any {
	return map[string]any{
		"promptTokens":     u.PromptTokens,
		"completionTokens": u.CompletionTokens,
		"totalTokens":      u.TotalTokens,
	}
}

// dropNulls removes fields the model left null, so a missing value is simply absent downstream.
func dropNulls(obj map[string]any) map[string]any {
	for k, v := range obj {
		if v == nil {
			delete(obj, k)
		}
	}
	return obj
}
