package ai

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func runChat(t *testing.T, reg llm.Registry, input map[string]any) (bool, workflow.FunctionOutput) {
	t.Helper()
	return runFunction(t, makeChatFunction(reg, NopUsageRecorder{}), "", input)
}

func TestChat_SuccessDeliversOutputViaFinish(t *testing.T) {
	m := &fakeModel{replies: []reply{{
		parts: []*genai.Part{{Text: "let me think", Thought: true}, {Text: "the answer is 42"}},
		usage: llm.Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7},
	}}}

	async, out := runChat(t, registryWith(m), map[string]any{
		"input":        "what is the answer?",
		"systemPrompt": "be terse",
		"model":        "big-one",
		"temperature":  0.5,
	})

	assert.True(t, async)
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "the answer is 42", out.Data["output"], "reasoning is not part of the answer")
	assert.Equal(t, map[string]any{"promptTokens": 3, "completionTokens": 4, "totalTokens": 7, "cachedTokens": 0}, out.Data["usage"])

	assert.Equal(t, []string{"big-one"}, m.asked)
	require.Len(t, m.requests, 1)
	assert.Equal(t, "be terse", m.requests[0].system)
	require.Len(t, m.requests[0].turns, 1)
	assert.Equal(t, genai.RoleUser, m.requests[0].turns[0].Role)
	assert.Equal(t, "what is the answer?", m.requests[0].lastText())
	require.NotNil(t, m.requests[0].temperature)
	assert.InDelta(t, 0.5, *m.requests[0].temperature, 0.0001)
}

func TestChat_MissingInputReturnsSyncError(t *testing.T) {
	async, out := runChat(t, registryWith(&fakeModel{}), map[string]any{"input": ""})
	assert.False(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestChat_UnknownProviderDeliveredAsErrorOutput(t *testing.T) {
	// Provider resolution happens inside the async goroutine (it may hit the secret store for
	// per-context keys), so an unknown provider surfaces as an async FunctionError, not a sync one.
	async, out := runChat(t, registryWith(&fakeModel{}), map[string]any{"input": "hi", "provider": "nope"})
	assert.True(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestChat_ResolvesProviderForExecutionEnvironment(t *testing.T) {
	// A factory registry returns a different provider per environment; the chat function must
	// resolve using execInfo.Environment so per-context keys (ADR-0031) bind to the right env.
	staging := &fakeModel{replies: []reply{finalAnswer("from staging")}}
	prod := &fakeModel{replies: []reply{finalAnswer("from prod")}}
	reg := llm.NewRegistry(map[string]llm.ProviderFactory{
		"openai": func(_ context.Context, env string) (llm.Provider, error) {
			if env == "staging" {
				return staging, nil
			}
			return prod, nil
		},
	}, "openai")

	_, out := runFunction(t, makeChatFunction(reg, NopUsageRecorder{}), "staging", map[string]any{"input": "hi"})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "from staging", out.Data["output"])
	assert.Empty(t, prod.requests)
}

func TestChat_ProviderErrorDeliveredAsErrorOutput(t *testing.T) {
	async, out := runChat(t, registryWith(&fakeModel{replies: []reply{{err: errors.New("boom")}}}), map[string]any{"input": "hi"})
	assert.True(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "boom")
}

func TestNormalizeResponse(t *testing.T) {
	text := genai.NewContentFromText("partial answer", genai.RoleModel)
	tests := []struct {
		name     string
		resp     *model.LLMResponse
		err      error
		wantText string
		wantErr  string
	}{
		{name: "answer", resp: &model.LLMResponse{Content: text}, wantText: "partial answer"},
		{name: "empty answer is not a failure", err: openaimodel.ErrNoTextOrToolContent},
		{name: "blocked before any content", resp: &model.LLMResponse{ErrorCode: "SAFETY", ErrorMessage: "blocked"}, wantErr: "SAFETY: blocked"},
		{name: "content cut off is kept", resp: &model.LLMResponse{ErrorCode: "MAX_TOKENS", Content: text}, wantText: "partial answer"},
		{name: "backend error", err: errors.New("boom"), wantErr: "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := normalizeResponse(tt.resp, tt.err)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantText, contentText(resp.Content))
		})
	}
}

// The call runs in its own goroutine, where a panic would stop the engine.
func TestChat_APanicFailsTheNode(t *testing.T) {
	reg := llm.NewRegistry(map[string]llm.ProviderFactory{
		"broken": func(context.Context, string) (llm.Provider, error) { panic("no provider") },
	}, "broken")

	async, out := runChat(t, reg, map[string]any{"input": "hi"})

	assert.True(t, async)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "no provider")
}
