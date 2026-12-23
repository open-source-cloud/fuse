package ai

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// runDataFn runs a data function against one model.
func runDataFn(t *testing.T, fn func(llm.Registry, UsageRecorder) workflow.Function, m *fakeModel, input map[string]any) (bool, workflow.FunctionOutput) {
	t.Helper()
	return runFunction(t, fn(registryWith(m), NopUsageRecorder{}), "", input)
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
	m := &fakeModel{replies: respond(`{"label":"Spam "}`, `{"label":"spam"}`)}
	model := metered(m)
	allowed := func(obj map[string]any) error {
		if obj["label"] != "spam" && obj["label"] != "ham" {
			return errors.New("label must be spam or ham")
		}
		return nil
	}

	obj, err := runStructured(context.Background(), model, structuredCall{
		Contents: userTurn("x"),
		Schema:   []field{{ParameterSchema: workflow.ParameterSchema{Name: "label", Type: "string", Required: true}}},
		Check:    allowed,
	})

	require.NoError(t, err)
	assert.Equal(t, "spam", obj["label"])
	assert.Equal(t, 24, model.usage().TotalTokens, "usage of the repair attempt is counted")
	require.Len(t, m.requests, 2)
	assert.Contains(t, m.requests[1].lastText(), "label must be spam or ham", "the repair prompt says what was wrong")
}

func TestRunStructured_ForwardsTemperature(t *testing.T) {
	m := &fakeModel{replies: respond(`{"a":"x"}`)}
	temp := float32(0)

	_, err := runStructured(context.Background(), metered(m), structuredCall{
		Contents:    userTurn("x"),
		Schema:      []field{{ParameterSchema: workflow.ParameterSchema{Name: "a", Type: "string"}}},
		Temperature: &temp,
	})

	require.NoError(t, err)
	require.NotNil(t, m.requests[0].temperature)
	assert.Zero(t, *m.requests[0].temperature)
}

func TestValidateFields_NullOptionalFieldIsAccepted(t *testing.T) {
	schema := []field{
		{ParameterSchema: workflow.ParameterSchema{Name: "name", Type: "string", Required: true}},
		{ParameterSchema: workflow.ParameterSchema{Name: "phone", Type: "string"}},
	}

	assert.NoError(t, validateFields(map[string]any{"name": "Ana", "phone": nil}, schema, ""))
	assert.Error(t, validateFields(map[string]any{"name": nil}, schema, ""), "a required field may not be null")
}
