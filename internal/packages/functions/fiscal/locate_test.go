package fiscal

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// scriptedModel answers each request with the next set of paths and keeps what it was sent.
type scriptedModel struct {
	answers  []map[string]any
	requests []string
}

func (m *scriptedModel) Name() string           { return "scripted" }
func (m *scriptedModel) JSONSchemaOutput() bool { return false }

func (m *scriptedModel) Model(context.Context, string) (model.LLM, error) { return m, nil }

func (m *scriptedModel) Capabilities() model.Capabilities { return model.Capabilities{} }

func (m *scriptedModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		var sent strings.Builder
		for _, content := range req.Contents {
			for _, part := range content.Parts {
				sent.WriteString(part.Text)
			}
		}
		m.requests = append(m.requests, sent.String())
		if len(m.requests) > len(m.answers) {
			yield(nil, errors.New("no more answers"))
			return
		}
		yield(&model.LLMResponse{Content: genai.NewContentFromFunctionCall("respond", m.answers[len(m.requests)-1], genai.RoleModel)}, nil)
	}
}

// cityPaths is where the fields of testdata/city.xml are.
func cityPaths() map[string]any {
	return map[string]any{
		"number": "cabecalho/num_nota", "issuedAt": "cabecalho/dt_emissao",
		"issuer.taxId": "prestador/@doc", "issuer.name": "prestador/nome",
		"recipient.taxId": "cliente/doc", "service.description": "discriminacao",
		"totals.total": "valor_total", "taxes.iss.amount": "valor_iss",
	}
}

func with(values map[string]any, key string, value any) map[string]any {
	values[key] = value
	return values
}

func readAny(t *testing.T, m *scriptedModel, content string) (bool, workflow.FunctionOutput) {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(map[string]any{"content": content})
	require.NoError(t, err)
	finished := make(chan workflow.FunctionOutput, 1)
	registry := llm.NewStaticRegistry(map[string]llm.Provider{"scripted": m}, "scripted")
	result, err := New(nil, registry, ai.NopUsageRecorder{}).Functions[1].Function(&workflow.ExecutionInfo{
		Input: input, Finish: func(out workflow.FunctionOutput) { finished <- out },
	})
	require.NoError(t, err)
	if !result.Async {
		return false, result.Output
	}
	return true, <-finished
}

func TestReadAnyXML_KnownLayoutDoesNotAskAModel(t *testing.T) {
	m := &scriptedModel{}

	async, out := readAny(t, m, sample(t, "nfe.xml"))

	assert.False(t, async)
	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, "nfe", out.Data["layout"])
	assert.Empty(t, m.requests)
}

func TestReadAnyXML_ModelOnlyPointsAtTheFields(t *testing.T) {
	m := &scriptedModel{answers: []map[string]any{cityPaths()}}

	_, out := readAny(t, m, sample(t, "city.xml"))

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assert.Equal(t, "unknown", out.Data["layout"])
	assert.Equal(t, cityPaths(), out.Data["paths"])
	assertFields(t, out.Data["notes"].([]any)[0].(map[string]any), map[string]any{
		"kind": "other", "status": "unknown", "number": "88", "issuedAt": "2026-12-05",
		"issuer.taxId": "11222333000181", "recipient.taxId": "52998224725",
		"totals.total": "1250.00", "taxes.iss.amount": "62.50", "service.description": "Ensaio de fotos",
	})
	require.Len(t, m.requests, 1)
	assert.Contains(t, m.requests[0], "prestador/@doc = 99.999.999/9999-99")
	assert.Contains(t, m.requests[0], "valor_total = a$ 9.999,99")
	for _, secret := range []string{"11.222", "529.982", "INVENTADA", "1.250", "Ensaio"} {
		assert.NotContains(t, m.requests[0], secret, "the values of the note stay in the engine")
	}
}

func TestReadAnyXML_WrongPathsAreAskedAgainOrFail(t *testing.T) {
	tests := []struct {
		name  string
		wrong map[string]any
		want  string
	}{
		{name: "tax id in a name", wrong: with(cityPaths(), "issuer.taxId", "prestador/nome"), want: "is not a valid CNPJ or CPF"},
		{name: "amount in a text", wrong: with(cityPaths(), "totals.total", "discriminacao"), want: "is not an amount"},
		{name: "made-up path", wrong: with(cityPaths(), "taxes.iss.rate", "valores/aliquota"), want: "no such element"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repaired := &scriptedModel{answers: []map[string]any{tt.wrong, cityPaths()}}
			_, out := readAny(t, repaired, sample(t, "city.xml"))
			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			assert.Contains(t, repaired.requests[1], tt.want)

			stubborn := &scriptedModel{answers: []map[string]any{tt.wrong, tt.wrong}}
			_, out = readAny(t, stubborn, sample(t, "city.xml"))
			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}

func TestReadXML_KnownPathsNeedNoModel(t *testing.T) {
	out := readXML(t, nil, map[string]any{"content": sample(t, "city.xml"), "paths": cityPaths()})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assertFields(t, out.Data["notes"].([]any)[0].(map[string]any), map[string]any{"number": "88", "totals.total": "1250.00"})
}

func TestReadXML_InvalidPaths(t *testing.T) {
	city := "<nota><a>1</a><a>2</a><d>2026-12-05</d><t>11222333000181</t><v>1.250</v></nota>"
	paths := func(key, value string) map[string]any {
		return with(map[string]any{"number": "d", "issuedAt": "d", "issuer.taxId": "t", "totals.total": "d"}, key, value)
	}
	tests := []struct {
		name  string
		paths any
		want  string
	}{
		{name: "not a map", paths: "a", want: ErrPathsInvalid.Error()},
		{name: "unknown field", paths: paths("cfop", "a"), want: `unknown field "cfop"`},
		{name: "missing field", paths: map[string]any{"number": "d"}, want: "no path for"},
		{name: "several notes", paths: paths("number", "a"), want: ErrSeveralNotes.Error()},
		{name: "amount with two readings", paths: paths("totals.total", "v"), want: "two ways"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := readXML(t, nil, map[string]any{"content": city, "paths": tt.paths})

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}
