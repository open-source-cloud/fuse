package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type stubRemover struct{ err error }

func (s stubRemover) Delete(string) error { return s.err }

func TestRegisterPackageHandler_HandleDelete(t *testing.T) {
	tests := map[string]struct {
		err    error
		status int
		code   string
		fields []string
	}{
		"deleted":   {nil, http.StatusOK, "", nil},
		"in use":    {&services.PackageInUseError{PackageID: "acme/erp", UsedBy: []string{"orders"}}, http.StatusConflict, PackageInUse, []string{"orders"}},
		"built-in":  {packages.ErrReservedPackageID, http.StatusBadRequest, BadRequest, []string{"packageID"}},
		"not saved": {repositories.ErrPackageNotFound, http.StatusNotFound, EntityNotFound, []string{"packageID"}},
		"no answer": {assert.AnError, http.StatusInternalServerError, InternalServerError, []string{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			process := &recordingProcess{}
			h := &RegisterPackageHandler{packageRemover: stubRemover{tt.err}}
			h.Process = process
			w := httptest.NewRecorder()
			r := mux.SetURLVars(httptest.NewRequest(http.MethodDelete, "/", nil), map[string]string{"packageID": "acme/erp"})

			require.NoError(t, h.HandleDelete(gen.PID{}, w, r))

			assert.Equal(t, tt.status, w.Code)
			if tt.err == nil {
				assert.JSONEq(t, `{"packageId":"acme/erp"}`, w.Body.String())
				assert.Equal(t, []any{cluster.Publish{Kind: cluster.NoticePackageSaved}}, process.sent)
				return
			}
			got := decodeError(t, w)
			assert.Equal(t, tt.code, got.Code)
			assert.Equal(t, tt.fields, got.Fields)
			assert.Empty(t, process.sent)
		})
	}
}

func TestOldVersionWithADeletedPackage_IsNotBroughtBack(t *testing.T) {
	// Arrange: version 1 uses the package, version 2 does not
	registry := packages.NewPackageRegistry()
	graphs := newTestGraphService(t)
	registry.Register(workflow.NewPackage("acme/erp", workflow.NewFunction("find", workflow.FunctionMetadata{Transport: transport.Pull}, nil)))
	for _, function := range []string{"acme/erp/find", "fuse/pkg/debug/nil"} {
		schema := mocks.SmallTestGraphSchema()
		schema.Nodes[len(schema.Nodes)-1].Function = function
		_, err := graphs.Upsert(schema.ID, schema)
		require.NoError(t, err)
	}
	registry.Unregister("acme/erp")

	rollback, activate := &RollbackSchemaHandler{graphService: graphs}, &ActivateSchemaVersionHandler{graphService: graphs}
	rollback.Process, activate.Process = &recordingProcess{}, &recordingProcess{}
	for name, handle := range map[string]func(gen.PID, http.ResponseWriter, *http.Request) error{
		"rollback": rollback.HandlePost, "activate": activate.HandlePost,
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"version":1}`)),
				map[string]string{"schemaID": mocks.SmallTestGraphSchema().ID, "version": "1"})

			require.NoError(t, handle(gen.PID{}, w, r))

			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, decodeError(t, w).Message, "acme/erp/find")
		})
	}
	history, err := graphs.GetVersionHistory(mocks.SmallTestGraphSchema().ID)
	require.NoError(t, err)
	assert.Equal(t, 2, history.ActiveVersion)
}
