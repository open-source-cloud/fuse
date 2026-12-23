package ai

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestModelChoices(t *testing.T) {
	tests := []struct {
		name     string
		fallback any
		want     []modelChoice
		wantErr  string
	}{
		{name: "none", want: []modelChoice{{"openai", "a"}}},
		{name: "same provider", fallback: []any{"b"}, want: []modelChoice{{"openai", "a"}, {"openai", "b"}}},
		{name: "typed list", fallback: []string{"b"}, want: []modelChoice{{"openai", "a"}, {"openai", "b"}}},
		{name: "other provider", fallback: []any{map[string]any{"provider": "gemini", "model": "c"}}, want: []modelChoice{{"openai", "a"}, {"gemini", "c"}}},
		{name: "default model of another provider", fallback: []any{map[string]any{"provider": "gemini"}}, want: []modelChoice{{"openai", "a"}, {"gemini", ""}}},
		{name: "one model without a list", fallback: "b", want: []modelChoice{{"openai", "a"}, {"openai", "b"}}},
		{name: "not a model", fallback: 42, wantErr: "must be a model id"},
		{name: "too many", fallback: []any{"1", "2", "3", "4", "5", "6"}, wantErr: "at most 5"},
		{name: "blank", fallback: []any{" "}, wantErr: "fallbackModels[0]"},
		{name: "same model again", fallback: []any{map[string]any{}}, wantErr: "fallbackModels[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := map[string]any{"provider": "openai", "model": "a"}
			if tt.fallback != nil {
				values["fallbackModels"] = tt.fallback
			}
			input, err := workflow.NewFunctionInputWith(values)
			require.NoError(t, err)

			got, err := modelChoices(input)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExtract_FallsBackToTheNextModel(t *testing.T) {
	const good = `{"vendor":"Acme","total":10}`
	tests := []struct {
		name       string
		first      []reply
		second     []reply
		wantTokens int
		wantErr    string
	}{
		{name: "first model fails", first: []reply{{err: errors.New("down")}}, second: respond(good), wantTokens: 12},
		{name: "first model never fits the fields", first: respond(`{}`, `{}`), second: respond(good), wantTokens: 36},
		{name: "every model fails", first: []reply{{err: errors.New("down")}}, second: []reply{{err: errors.New("also down")}}, wantErr: "also down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second := &fakeModel{replies: tt.first}, &fakeModel{replies: tt.second}
			registry := llm.NewStaticRegistry(map[string]llm.Provider{"one": first, "two": second}, "one")

			_, out := runFunction(t, makeExtractFunction(registry, NopUsageRecorder{}), "", map[string]any{
				"input": "Acme, 10 USD", "fields": invoiceFields,
				"fallbackModels": []any{map[string]any{"provider": "two", "model": "big"}},
			})

			assert.Equal(t, []string{"big"}, second.asked)
			if tt.wantErr != "" {
				require.Equal(t, workflow.FunctionError, out.Status)
				assert.Contains(t, out.Data["error"], tt.wantErr)
				return
			}
			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Equal(t, "Acme", out.Data["output"].(map[string]any)["vendor"])
			assert.Equal(t, tt.wantTokens, out.Data["usage"].(map[string]any)["totalTokens"], "tokens of every model count")
		})
	}
}
