package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/services"
)

func (a dataTableAPI) graphQL(t *testing.T) *GraphQLHandler {
	t.Helper()
	h := &GraphQLHandler{service: services.NewGraphQLService(a.svc, a.models, datamodel.NewRegistry(a.models))}
	h.Process = &recordingProcess{}
	return h
}

func TestGraphQLHandler_AnswersInTheShapeOfGraphQL(t *testing.T) {
	api := newDataTableAPI(t)
	tables, _ := api.handlers()
	h := api.graphQL(t)

	none := api.call(h.HandlePost, "", `{"query":"{ products { total } }"}`)
	require.Equal(t, http.StatusOK, api.call(tables.HandlePut, "products", productsTable).Code)

	assert.Equal(t, http.StatusBadRequest, none.Code)
	assert.JSONEq(t, `{"errors":[{"message":"no data table can be queried yet"}]}`, none.Body.String())
	for _, tt := range []struct {
		name, body, want string
		status           int
	}{
		{"not JSON", `query { products { total } }`, `the body must be a JSON object`, http.StatusBadRequest},
		{"no such field", `{"query":"{ orders { total } }"}`, `Cannot query field`, http.StatusBadRequest},
		{"no such operator", `{"query":"query($w: ProductsWhere) { products(where: $w) { total } }","variables":{"w":{"code":{"like":"a"}}}}`, "like", http.StatusOK},
		{"wrong limit", `{"query":"{ products(limit: 5000) { total } }"}`, services.CodeInvalidQuery, http.StatusOK},
		{"database down", `{"query":"{ products { total } }"}`, services.CodeDatabaseError, http.StatusOK},
		{"types only", `{"query":"{ __typename }"}`, `"__typename":"Query"`, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := api.call(h.HandlePost, "", tt.body)
			assert.Equal(t, tt.status, got.Code, got.Body)
			assert.Contains(t, got.Body.String(), tt.want)
			assert.NotContains(t, got.Body.String(), "127.0.0.1")
		})
	}
}

func TestGraphQLHandler_FollowsTablesAndModels(t *testing.T) {
	api := newDataTableAPI(t)
	tables, _ := api.handlers()
	h := api.graphQL(t)
	fields := func(name string) string {
		return api.call(h.HandlePost, "", `{"query":"{ __type(name: \"`+name+`\") { fields { name } } }"}`).Body.String()
	}
	require.Equal(t, http.StatusOK, api.call(tables.HandlePut, "products", productsTable).Code)
	before := fields("Products")

	require.NoError(t, api.models.Add(&datamodel.Model{ID: "product", Version: 2, Schema: json.RawMessage(
		`{"type":"object","required":["code"],"properties":{"code":{"type":"string","maxLength":8},"color":{"type":"string"}}}`)}))
	require.Equal(t, http.StatusOK, api.call(tables.HandlePut, "old-products", productsTable).Code)

	assert.JSONEq(t, `{"data":{"__type":{"fields":[{"name":"code"},{"name":"stock"}]}}}`, before)
	assert.JSONEq(t, `{"data":{"__type":{"fields":[{"name":"code"},{"name":"color"}]}}}`, fields("Products"))
	assert.JSONEq(t, `{"data":{"__type":{"fields":[{"name":"code"},{"name":"color"}]}}}`, fields("OldProducts"))
}
