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

// respondingProvider answers each call with the next respond-tool arguments and records requests.
type respondingProvider struct {
	replies  []string
	requests []llm.ChatRequest
}

func (s *respondingProvider) Name() string { return "scripted" }
func (s *respondingProvider) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	s.requests = append(s.requests, req)
	if len(s.requests) > len(s.replies) {
		return llm.ChatResponse{}, errors.New("no more scripted replies")
	}
	args := s.replies[len(s.requests)-1]
	return llm.ChatResponse{
		Message: llm.Message{
			Role:      llm.RoleAssistant,
			ToolCalls: []llm.ToolCall{{ID: "1", Name: respondToolName, Arguments: json.RawMessage(args)}},
		},
		Usage: llm.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
	}, nil
}

// runDataFn runs a data function and waits for its async output.
func runDataFn(t *testing.T, fn func(llm.Registry, UsageRecorder) workflow.Function, prov llm.Provider, input map[string]any) (workflow.FunctionResult, workflow.FunctionOutput) {
	t.Helper()
	reg := llm.NewStaticRegistry(map[string]llm.Provider{"stub": prov}, "stub")
	fnInput, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", "exec-1", "", fnInput)
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }

	res, err := fn(reg, NopUsageRecorder{})(execInfo)
	require.NoError(t, err)
	if !res.Async {
		return res, workflow.FunctionOutput{}
	}
	select {
	case out := <-done:
		return res, out
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async Finish")
		return res, workflow.FunctionOutput{}
	}
}

func TestParseFieldList(t *testing.T) {
	tests := []struct {
		name    string
		fields  any
		wantErr string
	}{
		{name: "missing", fields: nil, wantErr: "non-empty list"},
		{name: "empty", fields: []any{}, wantErr: "non-empty list"},
		{name: "no name", fields: []any{map[string]any{"type": "string"}}, wantErr: "has no name"},
		{name: "duplicate", fields: []any{map[string]any{"name": "a"}, map[string]any{"name": " a "}}, wantErr: "twice"},
		{name: "unknown type", fields: []any{map[string]any{"name": "a", "type": "date"}}, wantErr: "unknown type"},
		{name: "valid", fields: []any{map[string]any{"name": "a"}, map[string]any{"name": "b", "type": "float", "required": true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"fields": tt.fields})
			require.NoError(t, err)

			fields, err := parseFieldList(input, "fields")

			if tt.wantErr != "" {
				require.ErrorIs(t, err, errSchemaInvalid)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, fields, 2)
			assert.Equal(t, "string", fields[0].Type, "type defaults to string")
			assert.True(t, fields[1].Required)
		})
	}
}

func TestRunStructured_CheckFailureIsRepaired(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"label":"Spam "}`, `{"label":"spam"}`}}
	allowed := func(obj map[string]any) error {
		if obj["label"] != "spam" && obj["label"] != "ham" {
			return errors.New("label must be spam or ham")
		}
		return nil
	}

	obj, u, err := runStructured(context.Background(), prov, NopUsageRecorder{}, structuredCall{
		Function: "classify",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "x"}},
		Schema:   []workflow.ParameterSchema{{Name: "label", Type: "string", Required: true}},
		Check:    allowed,
	})

	require.NoError(t, err)
	assert.Equal(t, "spam", obj["label"])
	assert.Equal(t, 24, u.TotalTokens, "usage of the repair attempt is counted")
	require.Len(t, prov.requests, 2)
	last := prov.requests[1].Messages
	assert.Contains(t, last[len(last)-1].Content, "label must be spam or ham", "the repair prompt says what was wrong")
}

func TestRunStructured_ForwardsTemperature(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"a":"x"}`}}
	temp := float32(0)

	_, _, err := runStructured(context.Background(), prov, NopUsageRecorder{}, structuredCall{
		Messages:    []llm.Message{{Role: llm.RoleUser, Content: "x"}},
		Schema:      []workflow.ParameterSchema{{Name: "a", Type: "string"}},
		Temperature: &temp,
	})

	require.NoError(t, err)
	require.NotNil(t, prov.requests[0].Temperature)
	assert.Zero(t, *prov.requests[0].Temperature)
}

func TestValidateAgainstSchema_NullOptionalFieldIsAccepted(t *testing.T) {
	schema := []workflow.ParameterSchema{
		{Name: "name", Type: "string", Required: true},
		{Name: "phone", Type: "string"},
	}

	assert.NoError(t, validateAgainstSchema(map[string]any{"name": "Ana", "phone": nil}, schema))
	assert.Error(t, validateAgainstSchema(map[string]any{"name": nil}, schema), "a required field may not be null")
}
