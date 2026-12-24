package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dataTableAPI struct {
	t      *testing.T
	svc    services.DataTableService
	models repositories.DataModelRepository
}

func newDataTableAPI(t *testing.T) dataTableAPI {
	t.Helper()
	models, store := repositories.NewMemoryDataModelRepository(), secrets.NewMemorySecretStore()
	require.NoError(t, models.Add(&datamodel.Model{ID: "product", Schema: json.RawMessage(
		`{"type":"object","required":["code"],"properties":{"code":{"type":"string","maxLength":8},"stock":{"type":"integer"}}}`)}))
	// Nothing listens on this port.
	require.NoError(t, store.Set(t.Context(), secrets.Scope{Environment: "default"}, "cred/erp/dsn", "u:secret@tcp(127.0.0.1:1)/d"))
	return dataTableAPI{t: t, models: models, svc: services.NewDataTableService(
		repositories.NewMemoryDataTableRepository(), datamodel.NewRegistry(models), store, &config.Config{Environment: "default"})}
}

func (a dataTableAPI) call(handle func(gen.PID, http.ResponseWriter, *http.Request) error, name, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/v1/data-tables", strings.NewReader(body)), map[string]string{dataTablePathParam: name})
	require.NoError(a.t, handle(gen.PID{}, w, r))
	return w
}

func (a dataTableAPI) handlers() (*DataTableHandler, *DataTableQueryHandler) {
	table, query := &DataTableHandler{service: a.svc}, &DataTableQueryHandler{service: a.svc}
	table.Process, query.Process = &recordingProcess{}, &recordingProcess{}
	return table, query
}

const productsTable = `{"dataModel":"product","table":"products","key":["code"],"driver":"mysql","credential":"erp"}`

func TestDataTableHandlers_SaveReadListAndDelete(t *testing.T) {
	api := newDataTableAPI(t)
	h, _ := api.handlers()
	list := &DataTablesHandler{service: api.svc}
	list.Process = &recordingProcess{}

	saved := api.call(h.HandlePut, "products", productsTable)
	read := api.call(h.HandleGet, "products", "")
	all := api.call(list.HandleGet, "", "")
	deleted := api.call(h.HandleDelete, "products", "")

	require.Equal(t, http.StatusOK, saved.Code, saved.Body)
	assert.Equal(t, saved.Body.String(), read.Body.String())
	var table dtos.DataTableDTO
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &table))
	assert.Equal(t, "products", table.Name)
	assert.Equal(t, []string{"code"}, table.Key)
	assert.JSONEq(t, `{"items":[`+read.Body.String()+`]}`, all.Body.String())
	assert.Equal(t, http.StatusNoContent, deleted.Code)
	assert.Equal(t, http.StatusNotFound, api.call(h.HandleGet, "products", "").Code)
	assert.Equal(t, http.StatusNotFound, api.call(h.HandleDelete, "products", "").Code)
}

func TestDataTableHandler_SaveSaysWhatIsWrong(t *testing.T) {
	api := newDataTableAPI(t)
	h, _ := api.handlers()
	tests := []struct{ name, change, to, want string }{
		{"Products", "", "", "lower case"},
		{"products@2", "", "", "lower case"},
		{"products", `"product"`, `"order"`, "data model not found"},
		{"products", `"erp"`, `""`, "credential or secret"},
		{"products", `["code"]`, `["stock"]`, "stock must be required"},
		{"products", `"products"`, `"a;b"`, "table must be a name"},
		{"products", `"mysql"`, `"oracle"`, "driver must be"},
		{"products", `{`, ``, "body"},
	}
	for _, tt := range tests {
		w := api.call(h.HandlePut, tt.name, strings.Replace(productsTable, tt.change, tt.to, 1))

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assert.Contains(t, strings.ReplaceAll(w.Body.String(), `\"`, `"`), tt.want)
	}
}

func TestDataTableQueryHandler_Errors(t *testing.T) {
	api := newDataTableAPI(t)
	h, query := api.handlers()
	require.Equal(t, http.StatusOK, api.call(h.HandlePut, "products", productsTable).Code)
	require.Equal(t, http.StatusOK, api.call(h.HandlePut, "gone", strings.Replace(productsTable, `"erp"`, `"crm"`, 1)).Code)
	tests := []struct {
		table, body string
		status      int
		want        string
	}{
		{"products", `{"filter":{}}`, http.StatusBadRequest, "unknown field"},
		{"products", `{"where":{"cost":1}}`, http.StatusUnprocessableEntity, "The fields are code, stock"},
		{"missing", `{}`, http.StatusNotFound, "data table missing not found"},
		{"gone", `{}`, http.StatusConflict, "credential crm"},
		{"products", `{}`, http.StatusBadGateway, services.CodeDatabaseError},
	}
	for _, tt := range tests {
		w := api.call(query.HandlePost, tt.table, tt.body)

		assert.Equal(t, tt.status, w.Code, tt.body)
		assert.Contains(t, w.Body.String(), tt.want)
		assert.NotContains(t, w.Body.String(), "127.0.0.1")
	}

	require.NoError(t, api.models.Delete("product"))
	assert.Equal(t, http.StatusConflict, api.call(query.HandlePost, "products", `{}`).Code)
}
