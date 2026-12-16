package ai

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runClassify(t *testing.T, provider llm.Provider, input map[string]any) workflow.FunctionOutput {
	t.Helper()
	fnInput, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)

	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", "exec-1", "", fnInput)
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }
	registry := llm.NewStaticRegistry(map[string]llm.Provider{"stub": provider}, "stub")
	result, err := makeClassifyFunction(registry, NopUsageRecorder{})(execInfo)
	require.NoError(t, err)
	if !result.Async {
		return result.Output
	}
	select {
	case out := <-done:
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async Finish")
		return workflow.FunctionOutput{}
	}
}

// classifyStub answers each call with the next of its answers, repeating the last one.
type classifyStub struct {
	answers  []string
	err      error
	requests []llm.ChatRequest
}

func (s *classifyStub) Name() string { return "stub" }

func (s *classifyStub) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	s.requests = append(s.requests, req)
	if s.err != nil {
		return llm.ChatResponse{}, s.err
	}
	answer := s.answers[min(len(s.requests), len(s.answers))-1]
	return llm.ChatResponse{
		Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: "1", Name: respondToolName, Arguments: json.RawMessage(answer)}}},
		Usage:   llm.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7},
	}, nil
}

func TestClassify(t *testing.T) {
	const good = `{"label":"positive","confidence":0.9}`
	tests := []struct {
		name      string
		input     map[string]any // merged over the default input
		answers   []string
		err       error
		wantLabel string
		wantError string
		wantCalls int
	}{
		{name: "allowed label", answers: []string{good}, wantLabel: "positive", wantCalls: 1},
		{name: "trims and ignores case", input: map[string]any{"classes": []any{" Positive ", "negative"}}, answers: []string{`{"label":" POSITIVE","confidence":0.9}`}, wantLabel: "Positive", wantCalls: 1},
		{name: "label with comma", input: map[string]any{"classes": []string{"question, complaint", "praise"}}, answers: []string{`{"label":"question, complaint","confidence":1}`}, wantLabel: "question, complaint", wantCalls: 1},
		{name: "wrong label is repaired", answers: []string{`{"label":"neutral","confidence":0.8}`, good}, wantLabel: "positive", wantCalls: 2},
		{name: "wrong label twice", answers: []string{`{"label":"neutral","confidence":0.8}`}, wantError: "outside the allowed classes", wantCalls: 2},
		{name: "confidence above range", answers: []string{`{"label":"positive","confidence":1.5}`}, wantError: "confidence outside", wantCalls: 2},
		{name: "confidence below range", answers: []string{`{"label":"positive","confidence":-0.1}`}, wantError: "confidence outside", wantCalls: 2},
		{name: "provider error", err: errors.New("boom"), wantError: "boom", wantCalls: 1},
		{name: "unknown provider", input: map[string]any{"provider": "nope"}, wantError: "nope"},
		{name: "missing classes", input: map[string]any{"classes": nil}, wantError: "are required"},
		{name: "blank input", input: map[string]any{"input": " "}, wantError: "are required"},
		{name: "non-string class", input: map[string]any{"classes": []any{"positive", 1}}, wantError: "array of strings"},
		{name: "empty class", input: map[string]any{"classes": []any{" "}}, wantError: "empty or multi-line"},
		{name: "duplicate class", input: map[string]any{"classes": []any{"a", "A"}}, wantError: "duplicate class"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := map[string]any{"input": "I love this", "classes": []any{"positive", "negative"}}
			for key, value := range tt.input {
				input[key] = value
			}
			provider := &classifyStub{answers: tt.answers, err: tt.err}

			out := runClassify(t, provider, input)

			assert.Len(t, provider.requests, tt.wantCalls)
			if tt.wantError != "" {
				assert.Equal(t, workflow.FunctionError, out.Status)
				assert.Contains(t, out.Data["error"], tt.wantError)
				return
			}
			require.Equal(t, workflow.FunctionSuccess, out.Status)
			assert.Equal(t, tt.wantLabel, out.Data["output"].(map[string]any)["label"])
			assert.Equal(t, 7*tt.wantCalls, out.Data["usage"].(map[string]any)["totalTokens"])
		})
	}
}

func TestClassify_Request(t *testing.T) {
	provider := &classifyStub{answers: []string{`{"label":"positive","confidence":0.9}`}}
	runClassify(t, provider, map[string]any{"input": "I love this", "classes": []any{"positive", "negative"}, "temperature": 0.0})

	require.Len(t, provider.requests, 1)
	req := provider.requests[0]
	assert.Contains(t, req.Messages[1].Content, "positive\nnegative")
	require.NotNil(t, req.Temperature)
	assert.Zero(t, *req.Temperature)
	require.Len(t, req.Tools, 1)
	assert.Equal(t, "required", req.ToolChoice)
	label := req.Tools[0].Parameters["properties"].(map[string]any)["label"].(map[string]any)
	assert.Equal(t, []string{"positive", "negative"}, label["enum"])
}
