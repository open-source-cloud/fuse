package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type answersProcess struct {
	awakeablesProcess
	sent int
}

func (p *answersProcess) Send(any, any) error { p.sent++; return nil }

type anyEnvironment struct{ services.EnvironmentService }

func (anyEnvironment) IsValid(name string) bool { return name == "default" || name == "staging" }

func pendingAwakeable(t *testing.T) repositories.AwakeableRepository {
	t.Helper()
	repo := repositories.NewMemoryAwakeableRepository()
	require.NoError(t, repo.Save(&internalworkflow.Awakeable{
		ID: "awk-1", WorkflowID: workflow.ID("wf-1"), ExecID: workflow.NewExecID(1), Status: internalworkflow.AwakeablePending,
		Key: "5541", Environment: "default", Filter: "data.ok == true",
	}))
	return repo
}

func TestResolveAwakeableHandler_HandlePost_Filter(t *testing.T) {
	process := &answersProcess{}
	h := &ResolveAwakeableHandler{awakeableRepo: pendingAwakeable(t)}
	h.Process = process
	post := func(body string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/awakeables/awk-1/resolve", strings.NewReader(body))
		require.NoError(t, h.HandlePost(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"awakeableID": "awk-1"})))
		return w.Code
	}

	assert.Equal(t, http.StatusBadRequest, post(`{"data":{"ok":false}}`))
	assert.Zero(t, process.sent)
	assert.Equal(t, http.StatusOK, post(`{"data":{"ok":true}}`), "the wait went on")
	assert.Equal(t, 1, process.sent)
	assert.Equal(t, http.StatusBadRequest, post(`{"data":{"ok":true}}`), "it ended")
}

func TestResolveByKeyHandler_HandlePost(t *testing.T) {
	tests := []struct {
		name, body string
		code       int
		want       string
	}{
		{"text", `{"key":"5541","data":{"ok":true}}`, http.StatusOK, `{"items":[{"workflowId":"wf-1","awakeableId":"awk-1","status":"resolved"}]}`},
		{"number", `{"key":5541,"data":{"ok":true}}`, http.StatusOK, "wf-1"},
		{"the filter refuses it", `{"key":"5541","data":{"ok":false}}`, http.StatusNotFound, "no workflow waits"},
		{"another key", `{"key":"1"}`, http.StatusNotFound, "no workflow waits"},
		{"another environment", `{"key":"5541","data":{"ok":true},"environment":"staging"}`, http.StatusNotFound, "no workflow waits"},
		{"unknown environment", `{"key":"5541","environment":"nope"}`, http.StatusBadRequest, "unknown environment"},
		{"no key", `{"data":{"ok":true}}`, http.StatusBadRequest, "key is empty"},
		{"long idempotency key", `{"key":"5541","idempotencyKey":"` + strings.Repeat("a", 201) + `"}`, http.StatusBadRequest, "longer than 200"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &ResolveByKeyHandler{
				resolver: services.NewAwakeableResolver(pendingAwakeable(t), nil), environments: anyEnvironment{}, defaultEnvironment: "default",
			}
			h.Process = &answersProcess{}
			w := httptest.NewRecorder()

			require.NoError(t, h.HandlePost(gen.PID{}, w, httptest.NewRequest(http.MethodPost, "/v1/awakeables/resolve", strings.NewReader(tt.body))))

			assert.Equal(t, tt.code, w.Code)
			assert.Contains(t, w.Body.String(), tt.want)
		})
	}
}
