package ai

import (
	"context"
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
	"google.golang.org/genai"
)

// ChatFunctionID is the id of the chat function.
const ChatFunctionID = "chat"

// chatTimeout bounds a single chat completion call.
const chatTimeout = 2 * time.Minute

// ErrInputRequired is returned when the required input message is missing.
var ErrInputRequired = errors.New("ai/chat: input is required")

// ChatFunctionMetadata returns the metadata for the chat function.
func ChatFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			CustomParameters: false,
			Parameters: []workflow.ParameterSchema{
				{
					Name:        "input",
					Type:        "string",
					Required:    true,
					Description: "The user message / prompt sent to the model",
				},
				{
					Name:        "provider",
					Type:        "string",
					Required:    false,
					Description: "Provider registry key (e.g. openai, ollama). Defaults to the configured default provider",
				},
				{
					Name:        "model",
					Type:        "string",
					Required:    false,
					Description: "Model id. Defaults to the provider's configured default model",
				},
				{
					Name:        "systemPrompt",
					Type:        "string",
					Required:    false,
					Description: "Optional system instruction prepended to the conversation",
				},
				{
					Name:        "temperature",
					Type:        "float",
					Required:    false,
					Description: "Sampling temperature; if omitted the provider default is used",
				},
				{
					Name:        "outputSchema",
					Type:        "array",
					Required:    false,
					Description: "Optional list of {name,type,required,description} fields, which may be nested (docs/AI-DATA.md); when set the output is a validated object matching this schema (ADR-0030)",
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
					Name:        "output",
					Type:        "string",
					Required:    true,
					Description: "The model's text response",
				},
				{
					Name:        "model",
					Type:        "string",
					Required:    false,
					Description: "The model that answered",
				},
				{
					Name:        "usage",
					Type:        "map",
					Required:    false,
					Description: "Token usage: promptTokens, completionTokens, totalTokens, cachedTokens",
				},
			},
			Edges: make([]workflow.OutputEdgeMetadata, 0),
		},
	}
}

// makeChatFunction builds the ai/chat function, closing over the provider registry and the
// usage recorder (ADR-0029).
func makeChatFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input

		userInput := input.GetStr("input")
		if userInput == "" {
			return workflow.NewFunctionResultError(ErrInputRequired)
		}

		providerName := input.GetStr("provider")
		modelName := input.GetStr("model")
		call := structuredCall{
			Function:    ChatFunctionID,
			System:      input.GetStr("systemPrompt"),
			Contents:    userTurn(userInput),
			Schema:      parseOutputSchema(input),
			Temperature: optionalTemperature(input),
		}

		// Provider resolution and the completion run in their own goroutine and report back via
		// Finish so the WorkflowFunc pool worker is freed immediately (mirrors logic/timer).
		// Resolution is in here too because per-context provider keys (ADR-0031) may hit the
		// secret store, which is I/O we must keep off the pool worker.
		transport.Go(execInfo, func() {
			ctx, cancel := context.WithTimeout(execInfo.Context(), chatTimeout)
			defer cancel()

			m, err := openModel(ctx, providers, usage, ChatFunctionID, execInfo.Environment, providerName, modelName)
			if err != nil {
				execInfo.Finish(errorOutput(err.Error()))
				return
			}
			output, err := chat(ctx, m, call)
			if err != nil {
				log.Error().Err(err).Str("provider", m.provider).Msg("ai/chat completion failed")
				execInfo.Finish(errorOutput(err.Error()))
				return
			}
			execInfo.Finish(outputWithUsage(output, m.Name(), m.usage()))
		})

		return workflow.NewFunctionResultAsync(), nil
	}
}

// chat returns the model's text or, when the call has a schema, the validated object (ADR-0030).
func chat(ctx context.Context, m *meteredModel, call structuredCall) (any, error) {
	if len(call.Schema) > 0 {
		return runStructured(ctx, m, call)
	}
	turn, err := m.complete(ctx, call.Contents, &genai.GenerateContentConfig{
		SystemInstruction: systemInstruction(call.System),
		Temperature:       call.Temperature,
	})
	if err != nil {
		return nil, err
	}
	return contentText(turn), nil
}

// resolveProvider returns the named provider, or the registry default when name is empty, built
// for the given environment so per-context keys (ADR-0031) resolve against the running workflow.
func resolveProvider(ctx context.Context, providers llm.Registry, environment, name string) (llm.Provider, error) {
	if name != "" {
		return providers.Get(ctx, environment, name)
	}
	return providers.Default(ctx, environment)
}

// optionalTemperature extracts the temperature input if present and numeric.
func optionalTemperature(input *workflow.FunctionInput) *float32 {
	raw := input.Get("temperature")
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case float64:
		t := float32(v)
		return &t
	case float32:
		return &v
	case int:
		t := float32(v)
		return &t
	default:
		return nil
	}
}
