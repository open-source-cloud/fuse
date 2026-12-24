package ai

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var invoiceFields = []any{
	map[string]any{"name": "vendor", "type": "string", "required": true, "description": "Company that issued the invoice"},
	map[string]any{"name": "total", "type": "float", "required": true},
	map[string]any{"name": "dueDate", "type": "string", "description": "YYYY-MM-DD"},
}

func TestExtract_DeliversTypedFields(t *testing.T) {
	prov := &fakeModel{replies: respond(`{"vendor":"Acme","total":1250.5,"dueDate":null}`)}

	async, out := runDataFn(t, makeExtractFunction, prov, map[string]any{
		"input":        "Invoice from Acme. Total due: 1,250.50 USD.",
		"fields":       invoiceFields,
		"instructions": "Totals are in USD.",
	})

	assert.True(t, async)
	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, map[string]any{"vendor": "Acme", "total": 1250.5}, out.Data["output"], "null optional fields are dropped")
	assert.Equal(t, 12, out.Data["usage"].(map[string]any)["totalTokens"])

	req := prov.requests[0]
	require.Len(t, req.turns, 1)
	assert.Contains(t, req.system, "Never guess")
	assert.Contains(t, req.system, "Totals are in USD.")
	assert.Contains(t, req.lastText(), "Invoice from Acme")
	require.NotNil(t, req.temperature)
	assert.Zero(t, *req.temperature, "data functions default to temperature 0")
	props := req.parameters(0)["properties"].(map[string]any)
	assert.Contains(t, props, "dueDate")
}

func TestExtract_RepairsMissingRequiredField(t *testing.T) {
	prov := &fakeModel{replies: respond(`{"vendor":"Acme"}`, `{"vendor":"Acme","total":10}`)}

	_, out := runDataFn(t, makeExtractFunction, prov, map[string]any{"input": "Acme, 10 USD", "fields": invoiceFields})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Len(t, prov.requests, 2)
}

func TestExtract_FailsAfterRepairAttempts(t *testing.T) {
	prov := &fakeModel{replies: respond(`{"vendor":"Acme"}`, `{"vendor":"Acme"}`)}

	_, out := runDataFn(t, makeExtractFunction, prov, map[string]any{"input": "Acme", "fields": invoiceFields})

	require.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], `missing required field "total"`)
	assert.Equal(t, 24, out.Data["usage"].(map[string]any)["totalTokens"], "spent tokens are reported on failure too")
}

func TestExtract_InvalidInputIsASyncError(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
	}{
		{name: "no text", input: map[string]any{"input": "  ", "fields": invoiceFields}},
		{name: "no fields", input: map[string]any{"input": "Acme"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := &fakeModel{}

			async, out := runDataFn(t, makeExtractFunction, prov, tt.input)

			assert.False(t, async)
			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Empty(t, prov.requests, "no model call on invalid input")
		})
	}
}

func TestExtract_UsesTheProviderOfTheExecutionEnvironment(t *testing.T) {
	customerA := &fakeModel{replies: respond(`{"vendor":"A","total":1}`)}
	other := &fakeModel{}
	reg := llm.NewRegistry(map[string]llm.ProviderFactory{
		"openai": func(_ context.Context, env string) (llm.Provider, error) {
			if env == "customer-a" {
				return customerA, nil
			}
			return other, nil
		},
	}, "openai")
	_, out := runFunction(t, makeExtractFunction(reg, NopUsageRecorder{}), "customer-a", map[string]any{"input": "A, 1 USD", "fields": invoiceFields})

	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Len(t, customerA.requests, 1, "the customer's provider (and key) is used")
	assert.Empty(t, other.requests)
}
