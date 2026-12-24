package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dataModelAPI struct {
	t   *testing.T
	svc services.DataModelService
}

func newDataModelAPI(t *testing.T) dataModelAPI {
	t.Helper()
	repo := repositories.NewMemoryDataModelRepository()
	return dataModelAPI{t: t, svc: services.NewDataModelService(repo, datamodel.NewRegistry(repo), secrets.NewMemorySecretStore())}
}

// call sends a request to the handler of one route; name fills its path variable.
func (a dataModelAPI) call(handle func(gen.PID, http.ResponseWriter, *http.Request) error, method, name, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequest(method, "/v1/data-models", strings.NewReader(body)), map[string]string{dataModelPathParam: name})
	require.NoError(a.t, handle(gen.PID{}, w, r))
	return w
}

func (a dataModelAPI) model() *DataModelHandler {
	h := &DataModelHandler{service: a.svc}
	h.Process = &recordingProcess{}
	return h
}

func TestDataModelHandlers_SaveReadListAndDelete(t *testing.T) {
	api := newDataModelAPI(t)
	h := api.model()

	saved := api.call(h.HandlePut, http.MethodPut, "customer", `{"title":"Customer","type":"object"}`)
	api.call(h.HandlePut, http.MethodPut, "customer", `{"title":"Client","type":"object"}`)
	pinned := api.call(h.HandleGet, http.MethodGet, "customer@1", "")
	listHandler := &DataModelsHandler{service: api.svc}
	listHandler.Process = &recordingProcess{}
	list := api.call(listHandler.HandleGet, http.MethodGet, "", "")
	versionsHandler := &DataModelVersionsHandler{service: api.svc}
	versionsHandler.Process = &recordingProcess{}
	versions := api.call(versionsHandler.HandleGet, http.MethodGet, "customer", "")
	deleted := api.call(h.HandleDelete, http.MethodDelete, "customer", "")

	require.Equal(t, http.StatusOK, saved.Code, saved.Body)
	var answer dtos.SaveDataModelResponse
	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &answer))
	assert.True(t, answer.Created)
	assert.Equal(t, 1, answer.Model.Version)
	assert.JSONEq(t, `{"title":"Customer","type":"object"}`, string(answer.Model.Schema))
	assert.Contains(t, pinned.Body.String(), `"title":"Customer"`)
	assert.Contains(t, list.Body.String(), `"version":2`)
	assert.NotContains(t, list.Body.String(), `"schema"`)
	var all dtos.DataModelListResponse
	require.NoError(t, json.Unmarshal(versions.Body.Bytes(), &all))
	assert.Len(t, all.Items, 2)
	assert.Equal(t, http.StatusNoContent, deleted.Code)
	assert.Equal(t, http.StatusNotFound, api.call(h.HandleGet, http.MethodGet, "customer", "").Code)
}

func TestDataModelHandlers_Errors(t *testing.T) {
	api := newDataModelAPI(t)
	h := api.model()
	fromSQL := &DataModelFromSQLHandler{service: api.svc, defaultEnvironment: "default"}
	fromSQL.Process = &recordingProcess{}

	tests := []struct {
		name string
		got  *httptest.ResponseRecorder
		want int
	}{
		{"unknown model", api.call(h.HandleGet, http.MethodGet, "nope", ""), http.StatusNotFound},
		{"bad name", api.call(h.HandleGet, http.MethodGet, "No Good", ""), http.StatusBadRequest},
		{"bad schema", api.call(h.HandlePut, http.MethodPut, "customer", `{"required":1}`), http.StatusBadRequest},
		{"reference to nothing", api.call(h.HandlePut, http.MethodPut, "customer", `{"$ref":"fuse://data-models/nope"}`), http.StatusBadRequest},
		{"no body", api.call(h.HandlePut, http.MethodPut, "customer", ``), http.StatusBadRequest},
		{"body too large", api.call(h.HandlePut, http.MethodPut, "customer", `{"title":"`+strings.Repeat("a", maxDataModelBytes)+`"}`), http.StatusBadRequest},
		{"delete unknown", api.call(h.HandleDelete, http.MethodDelete, "nope", ""), http.StatusNotFound},
		{"from sql without a connection", api.call(fromSQL.HandlePost, http.MethodPost, "customer", `{"table":"t"}`), http.StatusBadRequest},
		{"from sql with an unknown secret", api.call(fromSQL.HandlePost, http.MethodPost, "customer", `{"table":"t","secret":"X"}`), http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got.Code, tt.got.Body)
		})
	}
}
