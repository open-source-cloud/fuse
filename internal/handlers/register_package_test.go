package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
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
