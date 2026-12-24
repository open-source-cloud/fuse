package ai

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// reply is one canned turn of a fakeModel.
type reply struct {
	parts []*genai.Part
	usage llm.Usage
	err   error
}

// finalAnswer is a turn with text only.
func finalAnswer(text string) reply {
	return reply{parts: []*genai.Part{genai.NewPartFromText(text)}, usage: llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}}
}

// toolCallResponse is a turn that calls one tool.
func toolCallResponse(callID, name, argsJSON string) reply {
	return reply{parts: []*genai.Part{toolCallPart(callID, name, argsJSON)}, usage: llm.Usage{PromptTokens: 2, CompletionTokens: 2, TotalTokens: 4}}
}

func toolCallPart(callID, name, argsJSON string) *genai.Part {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		panic(err)
	}
	return &genai.Part{FunctionCall: &genai.FunctionCall{ID: callID, Name: name, Args: args}}
}

// respond returns one turn per argument object, each calling the respond tool.
func respond(argsJSON ...string) []reply {
	replies := make([]reply, 0, len(argsJSON))
	for _, args := range argsJSON {
		r := toolCallResponse("1", respondToolName, args)
		r.usage = llm.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}
		replies = append(replies, r)
	}
	return replies
}

// request is what the model was asked, in the shape the tests assert on.
type request struct {
	system      string
	turns       []*genai.Content
	tools       []*genai.FunctionDeclaration
	mode        genai.FunctionCallingConfigMode
	temperature *float32
	schema      any
}

// lastText returns the text of the latest turn.
func (r request) lastText() string { return contentText(r.turns[len(r.turns)-1]) }

// parameters returns the JSON Schema of an offered tool.
func (r request) parameters(tool int) map[string]any {
	schema, _ := r.tools[tool].ParametersJsonSchema.(map[string]any)
	return schema
}

func (r request) toolNames() []string {
	names := make([]string, 0, len(r.tools))
	for _, t := range r.tools {
		names = append(names, t.Name)
	}
	return names
}

// text renders every turn as JSON, to look for things the model must never see.
func (r request) text(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(r.turns)
	require.NoError(t, err)
	return r.system + string(b)
}

// toolResult returns the first tool result in the conversation.
func (r request) toolResult(t *testing.T) *genai.FunctionResponse {
	t.Helper()
	for _, c := range r.turns {
		for _, p := range c.Parts {
			if p.FunctionResponse != nil {
				return p.FunctionResponse
			}
		}
	}
	require.Fail(t, "the request has no tool result")
	return nil
}

// fakeModel is both a provider and its only model. It plays its replies in order and records what
// it was asked.
type fakeModel struct {
	replies []reply
	// repeat plays the last reply again when the replies run out; otherwise the call fails.
	repeat   bool
	requests []request
	asked    []string // model names nodes asked for
	// jsonSchema makes the provider ask for structured answers as JSON text.
	jsonSchema bool
}

func (f *fakeModel) Name() string                     { return "stub" }
func (f *fakeModel) JSONSchemaOutput() bool           { return f.jsonSchema }
func (f *fakeModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (f *fakeModel) Model(_ context.Context, name string) (model.LLM, error) {
	f.asked = append(f.asked, name)
	return f, nil
}

func (f *fakeModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		f.requests = append(f.requests, recordRequest(req))
		i := len(f.requests) - 1
		if i >= len(f.replies) {
			if !f.repeat || len(f.replies) == 0 {
				yield(nil, errors.New("no more scripted replies"))
				return
			}
			i = len(f.replies) - 1
		}
		r := f.replies[i]
		if r.err != nil {
			yield(nil, r.err)
			return
		}
		yield(&model.LLMResponse{
			Content: &genai.Content{Role: genai.RoleModel, Parts: slices.Clone(r.parts)},
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:     int32(r.usage.PromptTokens),     //nolint:gosec // small test numbers
				CandidatesTokenCount: int32(r.usage.CompletionTokens), //nolint:gosec // small test numbers
				TotalTokenCount:      int32(r.usage.TotalTokens),      //nolint:gosec // small test numbers
			},
			TurnComplete: true,
		}, nil)
	}
}

func recordRequest(req *model.LLMRequest) request {
	rec := request{turns: slices.Clone(req.Contents)}
	if req.Config == nil {
		return rec
	}
	rec.system = contentText(req.Config.SystemInstruction)
	rec.temperature = req.Config.Temperature
	rec.schema = req.Config.ResponseJsonSchema
	for _, t := range req.Config.Tools {
		rec.tools = append(rec.tools, t.FunctionDeclarations...)
	}
	if tc := req.Config.ToolConfig; tc != nil && tc.FunctionCallingConfig != nil {
		rec.mode = tc.FunctionCallingConfig.Mode
	}
	return rec
}

func registryWith(m *fakeModel) llm.Registry {
	return llm.NewStaticRegistry(map[string]llm.Provider{"stub": m}, "stub")
}

func metered(m *fakeModel) *meteredModel {
	return &meteredModel{LLM: m, function: "test", provider: "stub", recorder: NopUsageRecorder{}}
}

// runFunction runs an ai function and waits for its output, whether it answers at once or through
// Finish.
func runFunction(t *testing.T, fn workflow.Function, environment string, input map[string]any) (async bool, out workflow.FunctionOutput) {
	t.Helper()
	fnInput, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), environment, fnInput)
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }

	res, err := fn(execInfo)
	require.NoError(t, err)
	if !res.Async {
		return false, res.Output
	}
	select {
	case out := <-done:
		return true, out
	case <-time.After(3 * time.Second):
		require.Fail(t, "timed out waiting for async Finish")
		return true, workflow.FunctionOutput{}
	}
}
