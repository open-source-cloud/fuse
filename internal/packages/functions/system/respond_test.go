package system

import (
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRespondFunction(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
		want  map[string]any // nil when the step must fail
	}{
		{name: "defaults", input: map[string]any{}, want: map[string]any{"status": 200, "body": nil}},
		{
			name:  "everything",
			input: map[string]any{"status": float64(404), "body": map[string]any{"a": 1}, "headers": map[string]any{"X-N": 7}},
			want:  map[string]any{"status": 404, "body": map[string]any{"a": 1}, "headers": map[string]any{"X-N": "7"}},
		},
		{name: "status is not whole", input: map[string]any{"status": 200.5}},
		{name: "status is text", input: map[string]any{"status": "200"}},
		{name: "status out of range", input: map[string]any{"status": 101}},
		{name: "headers are a list", input: map[string]any{"headers": []any{"a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(tt.input)
			require.NoError(t, err)

			result, _ := RespondFunction(&workflow.ExecutionInfo{Input: input})

			if tt.want == nil {
				assert.Equal(t, workflow.FunctionError, result.Output.Status)
				return
			}
			assert.Equal(t, workflow.FunctionSuccess, result.Output.Status)
			assert.Equal(t, tt.want, result.Output.Data)
		})
	}
}
