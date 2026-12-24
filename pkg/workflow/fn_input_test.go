package workflow_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFunctionInput(t *testing.T) {
	input, err := workflow.NewFunctionInputWith(map[string]any{
		"a": 1,
	})

	if err != nil {
		t.Fatalf("failed to create function input: %s", err)
	}

	if input.Get("a") != 1 {
		t.Fatalf("function input should return 1, got %d", input.Get("a"))
	}

	if input.GetStr("b") != "" {
		t.Fatalf("function input should return empty string, got %s", input.GetStr("b"))
	}

	if input.GetInt("c") != 0 {
		t.Fatalf("function input should return 0, got %d", input.GetInt("c"))
	}
}

func TestFunctionInput_GetAnySliceOrDefault(t *testing.T) {
	input, err := workflow.NewFunctionInputWith(map[string]any{
		"a": []any{1, 2, 3},
	})

	if err != nil {
		t.Fatalf("failed to create function input: %s", err)
	}

	slice := input.GetAnySliceOrDefault("a", []any{4, 5, 6})

	if len(slice) != 3 {
		t.Fatalf("function input should return 3, got %d", len(slice))
	}

	if slice[0] != 1 {
		t.Fatalf("function input should return 1, got %d", slice[0])
	}
}

func TestFunctionInput_GetFloat64Slice(t *testing.T) {
	tests := []struct {
		name    string
		value   any
		want    []float64
		wantErr bool
	}{
		{name: "not set"},
		{name: "empty text", value: " "},
		{name: "empty list", value: []any{}, want: []float64{}},
		{name: "float64 slice", value: []float64{2, 3.5}, want: []float64{2, 3.5}},
		{name: "decoded JSON list", value: []any{float64(2), 3}, want: []float64{2, 3}},
		{name: "int slice", value: []int{2, 3}, want: []float64{2, 3}},
		{name: "numbers as text", value: []any{"2", " 3.5 "}, want: []float64{2, 3.5}},
		{name: "list as JSON text", value: "[2, 3]", want: []float64{2, 3}},
		{name: "single number", value: 7, want: []float64{7}},
		{name: "word in the list", value: []any{2, "x"}, wantErr: true},
		{name: "null in the list", value: []any{2, nil}, wantErr: true},
		{name: "NaN", value: []any{"NaN"}, wantErr: true},
		{name: "text that is not a list", value: "[2, 3", wantErr: true},
		{name: "object", value: map[string]any{"a": 1}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"values": tt.value})
			require.NoError(t, err)

			got, err := input.GetFloat64Slice("values")

			if tt.wantErr {
				require.ErrorIs(t, err, workflow.ErrNotANumber)
				assert.Equal(t, []float64{9}, input.GetFloat64SliceOrDefault("values", []float64{9}))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFunctionInput_GetAnySliceOrDefault_ListForms(t *testing.T) {
	fallback := []any{"default"}
	tests := []struct {
		name  string
		value any
		want  []any
	}{
		{name: "not set", want: fallback},
		{name: "empty text", value: "", want: fallback},
		{name: "list", value: []any{"a", 1}, want: []any{"a", 1}},
		{name: "empty list", value: []any{}, want: []any{}},
		{name: "string slice", value: []string{"a", "b"}, want: []any{"a", "b"}},
		{name: "list as JSON text", value: `["a", "b"]`, want: []any{"a", "b"}},
		{name: "plain text", value: "a", want: []any{"a"}},
		{name: "null as text", value: "null", want: []any{"null"}},
		{name: "object", value: map[string]any{"a": 1}, want: []any{map[string]any{"a": 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"list": tt.value})
			require.NoError(t, err)

			assert.Equal(t, tt.want, input.GetAnySliceOrDefault("list", fallback))
		})
	}
}

func TestFunctionInput_GetObject(t *testing.T) {
	tests := []struct {
		name    string
		value   any
		want    map[string]any
		wantErr bool
	}{
		{name: "not set"},
		{name: "empty text", value: ""},
		{name: "object", value: map[string]any{"a": 1}, want: map[string]any{"a": 1}},
		{name: "object as JSON text", value: `{"a": "b"}`, want: map[string]any{"a": "b"}},
		{name: "plain text", value: "a=b", wantErr: true},
		{name: "null as text", value: "null", wantErr: true},
		{name: "list", value: []any{1}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"object": tt.value})
			require.NoError(t, err)

			got, err := input.GetObject("object")

			if tt.wantErr {
				require.ErrorIs(t, err, workflow.ErrNotAnObject)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
