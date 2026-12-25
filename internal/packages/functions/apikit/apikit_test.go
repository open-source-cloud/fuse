package apikit_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValue_ReadsTheDeclaredType(t *testing.T) {
	tests := []struct {
		name, typ string
		input     any
		want      any
		fails     bool
	}{
		{name: "not given", typ: apikit.TypeInt},
		{name: "empty text", typ: apikit.TypeString, input: ""},
		{name: "number as text", typ: apikit.TypeInt, input: "5", want: 5},
		{name: "number from JSON", typ: apikit.TypeInt, input: float64(5), want: 5},
		{name: "not a whole number", typ: apikit.TypeInt, input: 5.5, fails: true},
		{name: "not a number", typ: apikit.TypeInt, input: "five", fails: true},
		{name: "number where text goes", typ: apikit.TypeString, input: 7, want: "7"},
		{name: "false is a value", typ: apikit.TypeBool, input: false, want: false},
		{name: "bool as text", typ: apikit.TypeBool, input: "true", want: true},
		{name: "object as JSON text", typ: apikit.TypeMap, input: `{"a":1}`, want: map[string]any{"a": float64(1)}},
		{name: "list where an object goes", typ: apikit.TypeMap, input: []any{1}, fails: true},
		{name: "object where a list goes", typ: apikit.TypeList, input: map[string]any{}, fails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := apikit.Value(workflow.ParameterSchema{Name: "x", Type: tt.typ}, tt.input)

			if tt.fails {
				assert.EqualError(t, err, "x must be of type "+tt.typ)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReveal_FindsSecretsInside(t *testing.T) {
	got := apikit.Reveal(map[string]any{"list": []any{secrets.NewSecretValue("plain")}})

	assert.Equal(t, map[string]any{"list": []any{"plain"}}, got)
}

func TestExpand_KeepsAValueInItsPlace(t *testing.T) {
	expand := func(value string) (string, error) {
		return apikit.Expand("/things/{id}/x", func(string) string { return value })
	}

	escaped, err := expand("a/b?c")
	require.NoError(t, err)
	assert.Equal(t, "/things/a%2Fb%3Fc/x", escaped)

	_, err = expand("..")
	assert.ErrorIs(t, err, apikit.ErrInvalidID)
	_, err = expand("")
	assert.EqualError(t, err, "id is required")
}
