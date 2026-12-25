package contract_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const point = `{"type":"object","required":["x"],"properties":{"x":{"type":"integer"}}}`

func newChecker(t *testing.T) *contract.Checker {
	t.Helper()
	repo := repositories.NewMemoryDataModelRepository()
	require.NoError(t, repo.Add(&datamodel.Model{ID: "point", Version: 1, Schema: json.RawMessage(point)}))
	return contract.NewChecker(datamodel.NewRegistry(repo))
}

func schemaWith(input *workflow.DataContract, output *workflow.OutputContract, request *workflow.WebhookRequest) *workflow.GraphSchema {
	return &workflow.GraphSchema{
		ID: "s", Nodes: []*workflow.NodeSchema{{ID: "a", Function: "f"}}, Input: input, Output: output,
		TriggerConfig: &workflow.TriggerConfig{Type: workflow.TriggerWebhook, Webhook: &workflow.WebhookConfig{Path: "/x", Request: request}},
	}
}

func inline(schema string) *workflow.DataContract {
	return &workflow.DataContract{Schema: json.RawMessage(schema)}
}

func problemFields(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	var problems datamodel.Problems
	require.True(t, errors.As(err, &problems), "%v", err)
	fields := make([]string, len(problems))
	for i, p := range problems {
		fields[i] = p.Field
	}
	return fields
}

func TestChecker_CheckSchema(t *testing.T) {
	tests := []struct {
		name    string
		schema  *workflow.GraphSchema
		wantErr string
	}{
		{name: "saved model", schema: schemaWith(&workflow.DataContract{Model: "point"}, nil, nil)},
		{name: "output may be a list", schema: schemaWith(nil, &workflow.OutputContract{DataContract: *inline(`{"type":"array"}`)}, nil)},
		{name: "unknown model", schema: schemaWith(&workflow.DataContract{Model: "nope"}, nil, nil), wantErr: "input"},
		{name: "broken schema", schema: schemaWith(inline(`{"type":"objekt"}`), nil, nil), wantErr: "input"},
		{name: "input that is not an object", schema: schemaWith(inline(`{"type":"array"}`), nil, nil), wantErr: "must describe an object"},
		{name: "query that is not an object", schema: schemaWith(nil, nil, &workflow.WebhookRequest{Query: inline(`{"type":"string"}`)}), wantErr: "request.query must describe an object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newChecker(t).CheckSchema(tt.schema)

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, workflow.ErrInvalidContract)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestChecker_Input(t *testing.T) {
	loose := false
	tests := []struct {
		name     string
		contract *workflow.DataContract
		input    map[string]any
		want     []string
	}{
		{name: "nothing declared", input: map[string]any{"any": 1}},
		{name: "fits", contract: &workflow.DataContract{Model: "point"}, input: map[string]any{"x": 1}},
		{name: "strict is the default", contract: &workflow.DataContract{Model: "point"}, input: map[string]any{"x": 1, "y": 1}, want: []string{"y"}},
		{name: "not strict", contract: &workflow.DataContract{Model: "point", Strict: &loose}, input: map[string]any{"x": 1, "y": 1}},
		{name: "wrong type even when not strict", contract: &workflow.DataContract{Model: "point", Strict: &loose}, input: map[string]any{"x": "1"}, want: []string{"x"}},
		{name: "no input at all", contract: inline(point), want: []string{"x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newChecker(t).Input(schemaWith(tt.contract, nil, nil), tt.input)

			assert.Equal(t, tt.want, problemFields(t, err))
		})
	}
}

func TestChecker_NilCheckerWithNothingDeclared(t *testing.T) {
	var checker *contract.Checker
	schema := schemaWith(nil, nil, nil)

	assert.NoError(t, checker.Input(schema, map[string]any{"a": 1}))
	assert.NoError(t, checker.Output(schema, "x"))
}

func TestChecker_Query(t *testing.T) {
	typed := &workflow.WebhookRequest{Query: inline(`{"type":"object","properties":{"page":{"type":"integer"},"tags":{"type":"array","items":{"type":"string"}},"all":{"type":"boolean"}}}`)}
	tests := []struct {
		name       string
		request    *workflow.WebhookRequest
		query      map[string][]string
		want       map[string]any
		wantFields []string
	}{
		{name: "text without a declaration", request: &workflow.WebhookRequest{}, query: map[string][]string{"a": {"1"}, "b": {"1", "2"}}, want: map[string]any{"a": "1", "b": []any{"1", "2"}}},
		{name: "read as declared", request: typed, query: map[string][]string{"page": {"2"}, "tags": {"x"}, "all": {"true"}}, want: map[string]any{"page": float64(2), "tags": []any{"x"}, "all": true}},
		{name: "not a number", request: typed, query: map[string][]string{"page": {"two"}}, want: map[string]any{"page": "two"}, wantFields: []string{"page"}},
		{name: "credentials are left out", request: typed, query: map[string][]string{"access_token": {"s"}}, want: map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := newChecker(t).Query(tt.request, tt.query)

			assert.Equal(t, tt.wantFields, problemFields(t, err))
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tt.want)
			assert.JSONEq(t, string(wantJSON), string(gotJSON))
		})
	}
}

func TestChecker_Headers_OnlyTheNamedOnes(t *testing.T) {
	request := &workflow.WebhookRequest{Headers: &workflow.WebhookHeaders{Names: []string{"X-Request-Id", "X-Missing"}}}
	header := http.Header{"X-Request-Id": {"r1"}, "Authorization": {"Bearer s"}, "X-Other": {"o"}}

	got, err := newChecker(t).Headers(request, header)

	require.NoError(t, err)
	assert.Equal(t, map[string]any{"x-request-id": "r1"}, got)
}
