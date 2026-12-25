package ai

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"

	"github.com/rs/zerolog/log"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
)

const (
	callStatusSuccess = "success"
	callStatusError   = "error"
)

// errNoResponse is returned when a model ends its turn without a response or an error.
var errNoResponse = errors.New("the model returned no response")

// meteredModel wraps an adk-go model to record the calls and tokens of one ai function (ADR-0029)
// and to add them up for the node's usage output. adk-go drives it too, as the agent's model.
type meteredModel struct {
	model.LLM
	function string
	provider string
	recorder UsageRecorder
	// jsonSchema is the provider's JSONSchemaOutput.
	jsonSchema bool
	// onUsage, when set, also gets the tokens of every call.
	onUsage func(llm.Usage)

	mu    sync.Mutex
	total llm.Usage
}

// openModel resolves the provider of the workflow's environment and returns its metered model.
// Resolution may read the secret store (ADR-0031), so call it off the worker pool.
func openModel(ctx context.Context, providers llm.Registry, recorder UsageRecorder, function, environment, providerName, modelName string) (*meteredModel, error) {
	provider, err := resolveProvider(ctx, providers, environment, providerName)
	if err != nil {
		log.Error().Err(err).Str("function", function).Str("provider", providerName).Msg("ai provider resolution failed")
		return nil, err
	}
	m, err := provider.Model(ctx, modelName)
	if err != nil {
		log.Error().Err(err).Str("function", function).Str("provider", provider.Name()).Msg("ai model could not be built")
		return nil, err
	}
	return &meteredModel{LLM: m, function: function, provider: provider.Name(), recorder: recorder, jsonSchema: provider.JSONSchemaOutput()}, nil
}

// GenerateContent runs one model turn. A turn the backend reports as failed (refused, blocked or cut
// off before any content) is an error here, so every caller handles failures the same way.
func (m *meteredModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		status := callStatusSuccess
		defer func() { m.recorder.RecordCall(m.function, m.provider, m.Name(), status) }()

		for resp, err := range m.LLM.GenerateContent(ctx, req, stream) {
			if resp != nil && !resp.Partial {
				m.record(llm.UsageFrom(resp.UsageMetadata))
			}
			resp, err = normalizeResponse(resp, err)
			if err != nil {
				status = callStatusError
				yield(nil, err)
				return
			}
			if !yield(resp, nil) {
				return
			}
		}
	}
}

func (m *meteredModel) record(u llm.Usage) {
	m.recorder.RecordUsage(m.function, m.provider, m.Name(), u)
	if m.onUsage != nil {
		m.onUsage(u)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total.Add(u)
}

// usage returns the tokens used so far.
func (m *meteredModel) usage() llm.Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

// complete runs one turn and returns the model's content. It never returns nil content without an
// error.
func (m *meteredModel) complete(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.Content, error) {
	req := &model.LLMRequest{Model: m.Name(), Contents: contents, Config: config}
	for resp, err := range m.GenerateContent(ctx, req, false) {
		if err != nil {
			return nil, err
		}
		if !resp.Partial && resp.Content != nil {
			return resp.Content, nil
		}
	}
	return nil, errNoResponse
}

// normalizeResponse turns an error code without content into an error, and an answer without text or
// tool calls into an empty one: a model that has nothing to add after its tools ran is not a failure.
func normalizeResponse(resp *model.LLMResponse, err error) (*model.LLMResponse, error) {
	if errors.Is(err, openaimodel.ErrNoTextOrToolContent) {
		return &model.LLMResponse{Content: genai.NewContentFromText("", genai.RoleModel), TurnComplete: true}, nil
	}
	if err != nil {
		return nil, err
	}
	if resp.ErrorCode != "" && contentText(resp.Content) == "" && len(functionCalls(resp.Content)) == 0 {
		return nil, fmt.Errorf("the model returned no answer: %s: %s", resp.ErrorCode, resp.ErrorMessage)
	}
	return resp, nil
}

// contentText joins the text of a turn, leaving out the model's reasoning.
func contentText(c *genai.Content) string {
	if c == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range c.Parts {
		if p != nil && !p.Thought {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func functionCalls(c *genai.Content) []*genai.FunctionCall {
	if c == nil {
		return nil
	}
	var calls []*genai.FunctionCall
	for _, p := range c.Parts {
		if p != nil && p.FunctionCall != nil {
			calls = append(calls, p.FunctionCall)
		}
	}
	return calls
}

// userTurn is a conversation of a single user message.
func userTurn(text string) []*genai.Content {
	return []*genai.Content{genai.NewContentFromText(text, genai.RoleUser)}
}

// systemInstruction returns the system prompt of a request, or nil when there is none.
func systemInstruction(text string) *genai.Content {
	if text == "" {
		return nil
	}
	return genai.NewContentFromText(text, genai.RoleUser)
}
