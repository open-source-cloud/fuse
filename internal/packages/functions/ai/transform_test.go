package ai

import (
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var contactSchema = []any{
	map[string]any{"name": "fullName", "type": "string", "required": true},
	map[string]any{"name": "email", "type": "string", "required": true},
	map[string]any{"name": "country", "type": "string", "description": "ISO 3166-1 alpha-2 code"},
}

func TestTransform_MapsRecordToTargetSchema(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"fullName":"Ana Souza","email":"ana@example.com","country":"BR"}`}}

	res, out := runDataFn(t, makeTransformFunction, prov, map[string]any{
		"input":        map[string]any{"first": "Ana", "last": "Souza", "mail": "ANA@example.com", "pais": "Brasil"},
		"outputSchema": contactSchema,
		"temperature":  0.3,
	})

	assert.True(t, res.Async)
	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, map[string]any{"fullName": "Ana Souza", "email": "ana@example.com", "country": "BR"}, out.Data["output"])

	req := prov.requests[0]
	assert.Contains(t, req.Messages[1].Content, `"pais":"Brasil"`, "a record is sent as JSON")
	require.NotNil(t, req.Temperature)
	assert.InDelta(t, 0.3, *req.Temperature, 0.0001)
}

func TestTransform_TextRecordIsSentAsIs(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"fullName":"Ana","email":"a@b.c"}`}}

	_, out := runDataFn(t, makeTransformFunction, prov, map[string]any{
		"input":        "Ana <a@b.c>",
		"outputSchema": contactSchema,
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "Record:\nAna <a@b.c>", prov.requests[0].Messages[1].Content)
}

func TestTransform_InvalidInputIsASyncError(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
	}{
		{name: "no record", input: map[string]any{"outputSchema": contactSchema}},
		{name: "blank text", input: map[string]any{"input": " ", "outputSchema": contactSchema}},
		{name: "no schema", input: map[string]any{"input": map[string]any{"a": 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := &respondingProvider{}

			res, _ := runDataFn(t, makeTransformFunction, prov, tt.input)

			assert.False(t, res.Async)
			assert.Equal(t, workflow.FunctionError, res.Output.Status)
			assert.Empty(t, prov.requests)
		})
	}
}
