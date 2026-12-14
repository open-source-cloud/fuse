package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

// ClassifyFunctionID is the id of the classification function.
const ClassifyFunctionID = "classify"

// ErrClassifyInputRequired is returned when required classification input is missing.
var ErrClassifyInputRequired = errors.New("ai/classify: input and classes are required")

// ClassifyFunctionMetadata returns the metadata for the ai/classify function.
func ClassifyFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{Name: "input", Type: "string", Required: true, Description: "Text to classify"},
				{Name: "classes", Type: "array", Required: true, Description: "Allowed class labels"},
				{Name: "provider", Type: "string", Required: false, Description: "Provider registry key. Defaults to the configured default provider"},
				{Name: "model", Type: "string", Required: false, Description: "Model id. Defaults to the provider's configured default model"},
			},
			Edges: workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "output", Type: "map", Required: true, Description: "The selected class label and confidence"},
				{Name: "usage", Type: "map", Required: false, Description: "Token usage: promptTokens, completionTokens, totalTokens"},
			},
			Edges: []workflow.OutputEdgeMetadata{},
		},
	}
}

func makeClassifyFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		text := input.GetStr("input")
		rawClasses := input.Get("classes")
		classes, validClasses := stringSlice(rawClasses)
		if strings.TrimSpace(text) == "" || len(classes) == 0 {
			return workflow.NewFunctionResultError(ErrClassifyInputRequired)
		}
		if !validClasses {
			return workflow.NewFunctionResultError(errors.New("ai/classify: every class must be a string"))
		}
		for _, class := range classes {
			if strings.TrimSpace(class) == "" {
				return workflow.NewFunctionResultError(errors.New("ai/classify: classes must not contain empty labels"))
			}
		}

		providerName := input.GetStr("provider")
		messages := []llm.Message{
			{Role: llm.RoleSystem, Content: "Classify the input into exactly one of the allowed labels. Return a confidence score from 0 to 1."},
			{Role: llm.RoleUser, Content: fmt.Sprintf("Allowed labels: %s\n\nInput:\n%s", strings.Join(classes, ", "), text)},
		}
		schema := []workflow.ParameterSchema{
			{Name: "label", Type: "string", Required: true, Description: "One of the allowed class labels"},
			{Name: "confidence", Type: "float", Required: true, Description: "Confidence from 0 to 1"},
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
			defer cancel()

			provider, err := resolveProvider(ctx, providers, execInfo.Environment, providerName)
			if err != nil {
				log.Error().Err(err).Str("provider", providerName).Msg("ai/classify provider resolution failed")
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
				return
			}

			obj, u, err := structuredOutput(ctx, provider, input.GetStr("model"), messages, schema, usage, ClassifyFunctionID)
			if err == nil {
				label, _ := obj["label"].(string)
				if !containsString(classes, label) {
					err = fmt.Errorf("ai/classify: model returned label %q outside the allowed classes", label)
				} else if confidence, ok := obj["confidence"].(float64); !ok || confidence < 0 || confidence > 1 {
					err = errors.New("ai/classify: model returned confidence outside [0, 1]")
				}
			}
			if err != nil {
				log.Error().Err(err).Str("provider", provider.Name()).Msg("ai/classify completion failed")
				execInfo.Finish(workflow.NewFunctionOutput(workflow.FunctionError, map[string]any{"error": err.Error()}))
				return
			}
			execInfo.Finish(workflow.NewFunctionSuccessOutput(map[string]any{
				"output": obj,
				"usage":  map[string]any{"promptTokens": u.PromptTokens, "completionTokens": u.CompletionTokens, "totalTokens": u.TotalTokens},
			}))
		}()
		return workflow.NewFunctionResultAsync(), nil
	}
}

func stringSlice(value any) ([]string, bool) {
	switch values := value.(type) {
	case []string:
		return values, true
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if label, ok := value.(string); ok {
				result = append(result, label)
			} else {
				return nil, false
			}
		}
		return result, true
	default:
		return nil, false
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
