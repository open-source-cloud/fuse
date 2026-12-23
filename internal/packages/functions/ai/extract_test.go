package ai

import (
	"context"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var invoiceFields = []any{
	map[string]any{"name": "vendor", "type": "string", "required": true, "description": "Company that issued the invoice"},
	map[string]any{"name": "total", "type": "float", "required": true},
	map[string]any{"name": "dueDate", "type": "string", "description": "YYYY-MM-DD"},
}

func TestExtract_DeliversTypedFields(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"vendor":"Acme","total":1250.5,"dueDate":null}`}}

	res, out := runDataFn(t, makeExtractFunction, prov, map[string]any{
		"input":        "Invoice from Acme. Total due: 1,250.50 USD.",
		"fields":       invoiceFields,
		"instructions": "Totals are in USD.",
	})

	assert.True(t, res.Async)
	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, map[string]any{"vendor": "Acme", "total": 1250.5}, out.Data["output"], "null optional fields are dropped")
	assert.Equal(t, 12, out.Data["usage"].(map[string]any)["totalTokens"])

	req := prov.requests[0]
	require.Len(t, req.Messages, 2)
	assert.Equal(t, llm.RoleSystem, req.Messages[0].Role)
	assert.Contains(t, req.Messages[0].Content, "Never guess")
	assert.Contains(t, req.Messages[0].Content, "Totals are in USD.")
	assert.Contains(t, req.Messages[1].Content, "Invoice from Acme")
	require.NotNil(t, req.Temperature)
	assert.Zero(t, *req.Temperature, "data functions default to temperature 0")
	props := req.Tools[0].Parameters["properties"].(map[string]any)
	assert.Contains(t, props, "dueDate")
}

func TestExtract_RepairsMissingRequiredField(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"vendor":"Acme"}`, `{"vendor":"Acme","total":10}`}}

	_, out := runDataFn(t, makeExtractFunction, prov, map[string]any{"input": "Acme, 10 USD", "fields": invoiceFields})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Len(t, prov.requests, 2)
}

func TestExtract_FailsAfterRepairAttempts(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"vendor":"Acme"}`, `{"vendor":"Acme"}`}}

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
			prov := &respondingProvider{}

			res, _ := runDataFn(t, makeExtractFunction, prov, tt.input)

			assert.False(t, res.Async)
			assert.Equal(t, workflow.FunctionError, res.Output.Status)
			assert.Empty(t, prov.requests, "no model call on invalid input")
		})
	}
}

func TestExtract_UsesTheProviderOfTheExecutionEnvironment(t *testing.T) {
	customerA := &respondingProvider{replies: []string{`{"vendor":"A","total":1}`}}
	other := &respondingProvider{}
	reg := llm.NewRegistry(map[string]llm.ProviderFactory{
		"openai": func(_ context.Context, env string) (llm.Provider, error) {
			if env == "customer-a" {
				return customerA, nil
			}
			return other, nil
		},
	}, "openai")
	fnInput, err := workflow.NewFunctionInputWith(map[string]any{"input": "A, 1 USD", "fields": invoiceFields})
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo("wf-1", "exec-1", "customer-a", fnInput)
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }

	_, err = makeExtractFunction(reg, NopUsageRecorder{})(execInfo)
	require.NoError(t, err)

	select {
	case out := <-done:
		assert.Equal(t, workflow.FunctionSuccess, out.Status)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async Finish")
	}
	assert.Len(t, customerA.requests, 1, "the customer's provider (and key) is used")
	assert.Empty(t, other.requests)
}

// ordersSchema has what a field list cannot say: a list of objects, an enum and a $ref.
var ordersSchema = map[string]any{
	"type":     "object",
	"required": []any{"orders"},
	"properties": map[string]any{
		"orders": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/order"}},
	},
	"$defs": map[string]any{
		"order": map[string]any{
			"type":     "object",
			"required": []any{"id", "status"},
			"properties": map[string]any{
				"id":     map[string]any{"type": "integer"},
				"status": map[string]any{"type": "string", "enum": []any{"OPEN", "PAID"}},
				"note":   map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			},
		},
	},
}

func TestExtract_JSONSchemaDeliversNestedOutput(t *testing.T) {
	prov := &respondingProvider{replies: []string{`{"orders":[{"id":7,"status":"PAID","note":null}]}`}}

	_, out := runDataFn(t, makeExtractFunction, prov, map[string]any{"input": "Order 7 is paid", "schema": ordersSchema})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	orders := out.Data["output"].(map[string]any)["orders"].([]any)
	assert.Equal(t, "PAID", orders[0].(map[string]any)["status"])
	assert.Equal(t, ordersSchema, prov.requests[0].Tools[0].Parameters, "the model gets the schema as written")
}

func TestExtract_JSONSchemaRepairsAnInvalidNestedValue(t *testing.T) {
	prov := &respondingProvider{replies: []string{
		`{"orders":[{"id":7,"status":"SETTLED"}]}`,
		`{"orders":[{"id":7,"status":"PAID"}]}`,
	}}

	_, out := runDataFn(t, makeExtractFunction, prov, map[string]any{"input": "Order 7 is settled", "schema": ordersSchema})

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	require.Len(t, prov.requests, 2)
	repair := prov.requests[1].Messages
	assert.Contains(t, repair[len(repair)-1].Content, "SETTLED", "the model is told what was wrong")
}

func TestExtract_InvalidJSONSchemaIsASyncError(t *testing.T) {
	tests := []struct {
		name  string
		input map[string]any
	}{
		{name: "not an object", input: map[string]any{"schema": "string"}},
		{name: "root is a list", input: map[string]any{"schema": map[string]any{"type": "array"}}},
		{name: "unknown ref", input: map[string]any{"schema": map[string]any{
			"type": "object", "properties": map[string]any{"a": map[string]any{"$ref": "#/$defs/missing"}},
		}}},
		{name: "fields and schema", input: map[string]any{"schema": ordersSchema, "fields": invoiceFields}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := &respondingProvider{}
			tt.input["input"] = "text"

			res, _ := runDataFn(t, makeExtractFunction, prov, tt.input)

			assert.False(t, res.Async)
			assert.Equal(t, workflow.FunctionError, res.Output.Status)
			assert.Empty(t, prov.requests, "no model call on invalid input")
		})
	}
}
