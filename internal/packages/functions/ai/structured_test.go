package ai

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var testOutputSchema = []field{
	{ParameterSchema: workflow.ParameterSchema{Name: "answer", Type: "string", Required: true}},
	{ParameterSchema: workflow.ParameterSchema{Name: "score", Type: "int"}},
}

func TestValidateFields(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateFields(map[string]any{"answer": "hi", "score": float64(5)}, testOutputSchema, ""))
	assert.NoError(t, validateFields(map[string]any{"answer": "hi"}, testOutputSchema, ""))    // optional omitted
	assert.Error(t, validateFields(map[string]any{"score": float64(5)}, testOutputSchema, "")) // required missing
	assert.Error(t, validateFields(map[string]any{"answer": 1}, testOutputSchema, ""))         // wrong type
}

func TestParseRespond(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		parts []*genai.Part
		want  string
	}{
		{name: "respond call", parts: []*genai.Part{toolCallPart("1", respondToolName, `{"answer":"hi"}`)}, want: "hi"},
		{name: "only call under another name", parts: []*genai.Part{toolCallPart("1", "answer", `{"answer":"hi"}`)}, want: "hi"},
		{name: "JSON text", parts: []*genai.Part{{Text: `{"answer":"yo"}`}}, want: "yo"},
		{name: "plain text", parts: []*genai.Part{{Text: "not json"}}},
		{name: "nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj, err := parseRespond(&genai.Content{Role: genai.RoleModel, Parts: tt.parts})

			if tt.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, obj["answer"])
		})
	}
}

func TestRunStructured_ForcesTheRespondTool(t *testing.T) {
	t.Parallel()
	m := &fakeModel{replies: respond(`{"answer":"42","score":7}`)}
	model := metered(m)

	obj, err := runStructured(context.Background(), model, structuredCall{Contents: userTurn("q"), Schema: testOutputSchema})

	require.NoError(t, err)
	assert.Equal(t, map[string]any{"answer": "42", "score": float64(7)}, obj)
	assert.Equal(t, 12, model.usage().TotalTokens)
	assert.Equal(t, []string{respondToolName}, m.requests[0].toolNames())
	assert.Equal(t, genai.FunctionCallingConfigModeAny, m.requests[0].mode)
}

func TestRunStructured_UnreadableArgumentsAreRepaired(t *testing.T) {
	t.Parallel()
	m := &fakeModel{replies: append([]reply{{err: openaimodel.ErrFunctionCallArgs}}, respond(`{"answer":"42"}`)...)}

	obj, err := runStructured(context.Background(), metered(m), structuredCall{Contents: userTurn("q"), Schema: testOutputSchema})

	require.NoError(t, err)
	assert.Equal(t, "42", obj["answer"])
	assert.Contains(t, m.requests[1].lastText(), "was not valid")
}

func TestChat_StructuredOutputDeliversObject(t *testing.T) {
	m := &fakeModel{replies: respond(`{"answer":"structured"}`)}

	_, out := runChat(t, registryWith(m), map[string]any{
		"input":        "hello",
		"outputSchema": []any{map[string]any{"name": "answer", "type": "string", "required": true}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, map[string]any{"answer": "structured"}, out.Data["output"])
}

func TestChat_StructuredOutputAsJSONText(t *testing.T) {
	m := &fakeModel{jsonSchema: true, replies: []reply{finalAnswer(`{"score":1}`), finalAnswer(`{"answer":"structured"}`)}}

	_, out := runChat(t, registryWith(m), map[string]any{
		"input":        "hello",
		"outputSchema": []any{map[string]any{"name": "answer", "type": "string", "required": true}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{"answer": "structured"}, out.Data["output"])
	require.Len(t, m.requests, 2, "an answer that does not fit the schema is asked for again")
	for _, r := range m.requests {
		assert.Empty(t, r.tools)
		assert.Contains(t, r.schema, "properties")
	}
	assert.Contains(t, m.requests[1].lastText(), "Answer again with JSON")
	assert.NotContains(t, m.requests[1].lastText(), respondToolName)
}
