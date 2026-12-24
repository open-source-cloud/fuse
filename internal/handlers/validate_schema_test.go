package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateSchemaHandler_HandlePost(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantValid    bool
		wantProblems int
	}{
		{
			name: "valid", wantValid: true,
			body: `{"name":"s","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"},{"id":"b","function":"fuse/pkg/debug/nil"}],"edges":[{"id":"e","from":"a","to":"b"}]}`,
		},
		{
			name: "two errors", wantProblems: 2,
			body: `{"name":"s","nodes":[{"id":"a","function":"nope"},{"id":"b","function":"no/pe"}],"edges":[{"id":"e","from":"a","to":"b"}]}`,
		},
		{name: "not JSON", body: `{"name":`, wantProblems: 1},
		{name: "empty body", body: ``, wantProblems: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			service := newTestGraphService(t)
			h := &ValidateSchemaHandler{graphService: service}
			h.Process = &recordingProcess{}
			r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, "/v1/schemas/s1/validate", strings.NewReader(tt.body)),
				map[string]string{"schemaID": "s1"})
			w := httptest.NewRecorder()

			// Act
			err := h.HandlePost(gen.PID{}, w, r)

			// Assert
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, w.Code)
			var res dtos.ValidateSchemaResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
			assert.Equal(t, "s1", res.SchemaID)
			assert.Equal(t, tt.wantValid, res.Valid)
			assert.NotNil(t, res.Problems, "an empty list, not null")
			assert.Len(t, res.Problems, tt.wantProblems)
			_, err = service.FindByID("s1")
			assert.Error(t, err, "a check must not save the schema")
		})
	}
}
