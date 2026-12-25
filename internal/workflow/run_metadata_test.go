package workflow

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunMetadata(t *testing.T) {
	input := map[string]any{
		"client": map[string]any{"id": 12345678.0, "name": " Acme "},
		"vip":    true, "tags": []any{"a"}, "long": strings.Repeat("é", 300), "sneaky": "{{input.vip}}",
	}
	tests := map[string]struct {
		value string
		want  string // empty means left out
	}{
		"fixed text":                    {value: "billing", want: "billing"},
		"field":                         {value: "{{input.vip}}", want: "true"},
		"number in full":                {value: "{{ input.client.id }}", want: "12345678"},
		"text around fields":            {value: "{{lower(input.client.name)}}-{{input.vip}}", want: "acme -true"},
		"spaces at the ends":            {value: "{{input.client.name}}", want: "Acme"},
		"missing field":                 {value: "{{input.other}}"},
		"missing object":                {value: "{{input.other.id}}"},
		"list":                          {value: "{{input.tags}}"},
		"cut to what is stored":         {value: "{{input.long}}", want: strings.Repeat("é", MaxRunMetadataValue)},
		"braces in a value do not run":  {value: "{{input.sneaky}}", want: "{{input.vip}}"},
		"braces that do not close stay": {value: "{{input.vip", want: "{{input.vip"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			schema := &GraphSchema{RunMetadata: map[string]string{"value": tt.value, "other": "kept"}}
			require.NoError(t, schema.CheckRunMetadata())

			got, _ := schema.runMetadataOf(input)

			want := map[string]string{"other": "kept"}
			if tt.want != "" {
				want["value"] = tt.want
			}
			assert.Equal(t, want, got)
		})
	}
}

func TestCheckRunMetadata_Refuses(t *testing.T) {
	many := map[string]string{}
	for _, letter := range "abcdefghijk" {
		many[string(letter)] = "x"
	}
	tests := map[string]map[string]string{
		"too many":             many,
		"name with a dot":      {"client.id": "x"},
		"empty name":           {"": "x"},
		"long name":            {strings.Repeat("a", 65): "x"},
		"secret":               {"client": "{{secret:token}}"},
		"credential":           {"client": "{{credential:a.b}}"},
		"unknown name":         {"client": "{{start.client}}"},
		"function that loops":  {"client": "{{len(input.a)}}"},
		"nothing between them": {"client": "{{}}"},
	}
	for name, metadata := range tests {
		t.Run(name, func(t *testing.T) {
			err := (&GraphSchema{RunMetadata: metadata}).CheckRunMetadata()

			assert.ErrorIs(t, err, ErrInvalidRunMetadata)
		})
	}
}
