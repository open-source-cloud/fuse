package data_test

import (
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const orderSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"integer"},"buyer":{"type":"object","properties":{"name":{"type":"string"}}}}}`

// runModel executes a data function in an engine that has the data model "order", version 1.
func runModel(t *testing.T, fn, input string) workflow.FunctionOutput {
	t.Helper()
	repo := repositories.NewMemoryDataModelRepository()
	require.NoError(t, repo.Add(&datamodel.Model{ID: "order", Schema: json.RawMessage(orderSchema)}))
	var in obj
	require.NoError(t, json.Unmarshal([]byte(input), &in))
	return runPackage(t, data.New(datamodel.NewRegistry(repo), nil), fn, in)
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{
			"a list", `{"dataModel":"order","items":[{"id":1},{"id":2}]}`,
			`{"items":[{"id":1},{"id":2}],"count":2,"errors":[],"errorCount":0}`,
		},
		{
			"one value", `{"dataModel":"order@1","data":{"id":1}}`,
			`{"result":{"id":1}}`,
		},
		{
			"rows from a file", `{"dataModel":"order","shape":true,"items":[{"id":"1","buyer.name":"Ana"}]}`,
			`{"items":[{"id":1,"buyer":{"name":"Ana"}}],"count":1,"errors":[],"errorCount":0}`,
		},
		{
			"an empty list", `{"dataModel":"order","items":[]}`,
			`{"items":[],"count":0,"errors":[],"errorCount":0}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runModel(t, data.ValidateFunctionID, tt.input)

			require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
			assertJSON(t, tt.want, out.Data)
		})
	}
}

func TestValidate_SkipsItemsThatDoNotFit(t *testing.T) {
	out := runModel(t, data.ValidateFunctionID, `{"dataModel":"order","shape":true,"onError":"skip","items":[{"id":"x"},{"id":"2"}]}`)

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assertJSON(t, `{"items":[{"id":2}],"count":1,"errorCount":1,"errors":[{"index":0,"error":"id: cannot read \"x\" as integer"}]}`, out.Data)
}

func TestValidate_Errors(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"no model named", `{"items":[]}`, "dataModel is required"},
		{"an unknown model", `{"dataModel":"nope","items":[]}`, "data model not found"},
		{"an unknown version", `{"dataModel":"order@2","items":[]}`, "order@2: data model not found"},
		{"nothing to check", `{"dataModel":"order"}`, "either items or data"},
		{"items and data", `{"dataModel":"order","items":[],"data":{}}`, "either items or data"},
		{"an item that does not fit", `{"dataModel":"order","items":[{"id":1},{"id":"2"}]}`, "item 1: "},
		{"data that does not fit", `{"dataModel":"order","data":{}}`, "data does not fit the data model order"},
		{"shaping text", `{"dataModel":"order","shape":true,"items":["a"]}`, "only an object can be shaped"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := runModel(t, data.ValidateFunctionID, tt.input)

			require.Equal(t, workflow.FunctionError, out.Status, "%v", out.Data)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}

func TestModel(t *testing.T) {
	out := runModel(t, data.ModelFunctionID, `{"dataModel":"order"}`)

	require.Equal(t, workflow.FunctionSuccess, out.Status, "%v", out.Data)
	assertJSON(t, `{"name":"order","version":1,"schema":`+orderSchema+`}`, out.Data)
}
