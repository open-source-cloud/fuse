package ai

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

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
		{name: "wrong label twice", answers: []string{`{"label":"neutral","confidence":0.8}`}, wantError: "must be one of positive, negative", wantCalls: 2},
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
			m := &fakeModel{replies: respond(tt.answers...), repeat: true}
			if tt.err != nil {
				m.replies = []reply{{err: tt.err}}
			}

			_, out := runDataFn(t, makeClassifyFunction, m, input)

			assert.Len(t, m.requests, tt.wantCalls)
			if tt.wantError != "" {
				assert.Equal(t, workflow.FunctionError, out.Status)
				assert.Contains(t, out.Data["error"], tt.wantError)
				return
			}
			require.Equal(t, workflow.FunctionSuccess, out.Status)
			assert.Equal(t, tt.wantLabel, out.Data["output"].(map[string]any)["label"])
			assert.Equal(t, 12*tt.wantCalls, out.Data["usage"].(map[string]any)["totalTokens"])
		})
	}
}

func TestClassify_Request(t *testing.T) {
	m := &fakeModel{replies: respond(`{"label":"positive","confidence":0.9}`)}

	runDataFn(t, makeClassifyFunction, m, map[string]any{"input": "I love this", "classes": []any{"positive", "negative"}, "temperature": 0.0})

	require.Len(t, m.requests, 1)
	req := m.requests[0]
	assert.Contains(t, req.lastText(), "positive\nnegative")
	require.NotNil(t, req.temperature)
	assert.Zero(t, *req.temperature)
	assert.Equal(t, genai.FunctionCallingConfigModeAny, req.mode)
	label := req.parameters(0)["properties"].(map[string]any)["label"].(map[string]any)
	assert.Equal(t, []string{"positive", "negative"}, label["enum"])
}
