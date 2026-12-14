package ai

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func runClassify(t *testing.T, provider *stubProvider, input map[string]any) (workflow.FunctionResult, workflow.FunctionOutput) {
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
		return result, result.Output
	}
	select {
	case out := <-done:
		return result, out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async Finish")
		return result, workflow.FunctionOutput{}
	}
}

func TestClassify_SuccessReturnsAllowedLabelAndConfidence(t *testing.T) {
	provider := &stubProvider{
		name: "stub",
		resp: llm.ChatResponse{
			Message: llm.Message{ToolCalls: []llm.ToolCall{{
				ID: "1", Name: respondToolName,
				Arguments: json.RawMessage(`{"label":"positive","confidence":0.9}`),
			}}},
			Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7},
		},
	}
	result, out := runClassify(t, provider, map[string]any{
		"input":   "I love this",
		"classes": []any{"positive", "negative"},
	})

	assert.True(t, result.Async)
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, map[string]any{"label": "positive", "confidence": 0.9}, out.Data["output"])
	assert.Equal(t, 7, out.Data["usage"].(map[string]any)["totalTokens"])
	require.Len(t, provider.last.Tools, 1)
	assert.Equal(t, "required", provider.last.ToolChoice)
	assert.Contains(t, provider.last.Messages[1].Content, "positive, negative")
}

func TestClassify_RejectsLabelOutsideAllowedClasses(t *testing.T) {
	provider := &stubProvider{
		name: "stub",
		resp: llm.ChatResponse{Message: llm.Message{ToolCalls: []llm.ToolCall{{
			ID: "1", Name: respondToolName,
			Arguments: json.RawMessage(`{"label":"neutral","confidence":0.8}`),
		}}}},
	}
	result, out := runClassify(t, provider, map[string]any{
		"input":   "It is okay",
		"classes": []any{"positive", "negative"},
	})
	assert.True(t, result.Async)
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], "outside the allowed classes")
}

func TestClassify_RejectsInvalidInputSynchronously(t *testing.T) {
	provider := &stubProvider{name: "stub"}
	for _, input := range []map[string]any{
		{"input": "hello"},
		{"input": "hello", "classes": []any{"positive", 1}},
		{"input": "hello", "classes": []any{""}},
	} {
		result, out := runClassify(t, provider, input)
		assert.False(t, result.Async)
		assert.Equal(t, workflow.FunctionError, out.Status)
	}
}
