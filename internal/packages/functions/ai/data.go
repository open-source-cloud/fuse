package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// Data functions (ai/extract, ai/transform, ai/classify) turn text or records into typed objects on top of
// structured output (ADR-0030). They share input parsing, the async run and the output shape.

// dataTemperature is the default sampling temperature of data functions: data work wants the
// same answer for the same input.
const dataTemperature float32 = 0

// commonDataParameters are the provider, model and temperature inputs of every data function.
func commonDataParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{Name: "instructions", Type: "string", Required: false, Description: "Extra rules for the model, added to the system prompt"},
		{Name: "provider", Type: "string", Required: false, Description: "Provider registry key. Defaults to the configured default provider"},
		{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
		fallbackModelsParameter(),
		{Name: "temperature", Type: "float", Required: false, Default: 0, Description: "Sampling temperature. Defaults to 0 so the same input gives the same output"},
	}
}

// fallbackModelsParameter is the input that names the models to try next.
func fallbackModelsParameter() workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: "fallbackModels", Type: "array", Required: false, Description: "Models to try, in order, when the model fails or its answer is not valid: a list of model ids, or of {provider, model} for another provider"}
}

// dataOutputMetadata is the output of every data function.
func dataOutputMetadata(description string) workflow.OutputMetadata {
	return workflow.OutputMetadata{
		Parameters: []workflow.ParameterSchema{
			{Name: "output", Type: "map", Required: true, Description: description},
			{Name: "model", Type: "string", Required: true, Description: "The model that answered"},
			{Name: "usage", Type: "map", Required: false, Description: "Token usage: promptTokens, completionTokens, totalTokens, cachedTokens"},
		},
		Edges: []workflow.OutputEdgeMetadata{},
	}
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

// runDataFunction runs the structured call off the worker pool and finishes the node with
// {output, model, usage}. When a model fails or cannot produce a valid answer, the next one of the
// node's fallbackModels gets the call. Models are opened for the workflow's environment, so
// per-environment keys from secrets or credentials apply (ADR-0031).
func runDataFunction(execInfo *workflow.ExecutionInfo, providers llm.Registry, usage UsageRecorder, call structuredCall) (workflow.FunctionResult, error) {
	choices, err := modelChoices(execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(fmt.Errorf("ai/%s: %w", call.Function, err))
	}
	transport.Go(execInfo, func() {
		contents, err := withImages(execInfo.Context(), call.Files, call.Contents, call.Images)
		if err != nil {
			execInfo.Finish(failedOutput(call.Function, err, llm.Usage{}))
			return
		}
		call.Contents = contents
		answer, err := askModels(execInfo, providers, usage, choices, call)
		if err != nil {
			execInfo.Finish(failedOutput(call.Function, err, answer.usage))
			return
		}
		execInfo.Finish(outputWithUsage(call.clean(answer.object), answer.model, answer.usage))
	})
	return workflow.NewFunctionResultAsync(), nil
}

// structuredAnswer is the object a model gave, with the tokens of every model that was asked.
type structuredAnswer struct {
	object map[string]any
	model  string
	usage  llm.Usage
}

// askModels runs the call on each model until one gives a valid answer.
func askModels(execInfo *workflow.ExecutionInfo, providers llm.Registry, usage UsageRecorder, choices []modelChoice, call structuredCall) (structuredAnswer, error) {
	ctx := execInfo.Context()
	var answer structuredAnswer
	failures := make([]error, 0, len(choices))
	for _, choice := range choices {
		obj, m, err := runOnModel(ctx, providers, usage, execInfo.Environment, choice, call)
		if m != nil {
			answer.usage.Add(m.usage())
		}
		if err == nil {
			answer.object, answer.model = obj, m.Name()
			return answer, nil
		}
		log.Error().Err(err).Str("function", call.Function).Str("provider", choice.provider).Str("model", choice.model).Msg("ai structured call failed")
		failures = append(failures, err)
		if ctx.Err() != nil {
			break
		}
	}
	return answer, errors.Join(failures...)
}

// runOnModel runs the call on one model, with its own timeout. The model is nil when it could not be
// opened.
func runOnModel(ctx context.Context, providers llm.Registry, usage UsageRecorder, environment string, choice modelChoice, call structuredCall) (map[string]any, *meteredModel, error) {
	ctx, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	m, err := openModel(ctx, providers, usage, call.Function, environment, choice.provider, choice.model)
	if err != nil {
		return nil, nil, err
	}
	obj, err := runStructured(ctx, m, call)
	return obj, m, err
}

// outputWithUsage builds the {output, model, usage} result ai functions share.
func outputWithUsage(output any, model string, u llm.Usage) workflow.FunctionOutput {
	return workflow.NewFunctionSuccessOutput(map[string]any{"output": output, "model": model, "usage": usageMap(u)})
}

// failedOutput builds a terminal error output that still reports the tokens spent.
func failedOutput(function string, err error, u llm.Usage) workflow.FunctionOutput {
	return workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{
		"error": fmt.Sprintf("ai/%s: %s", function, err),
		"usage": usageMap(u),
	})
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
		"cachedTokens":     u.CachedTokens,
	}
}
