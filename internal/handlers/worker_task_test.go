package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	workerProcess struct {
		awakeablesProcess
		node workerNode
	}
	workerNode struct {
		gen.Node
		*fakeSender
	}
)

func (p workerProcess) Node() gen.Node          { return p.node }
func (n workerNode) Send(to, message any) error { return n.fakeSender.Send(to, message) }

// workerAPI calls the handlers of workers with a key, or without one when key is nil.
type workerAPI struct {
	t      *testing.T
	key    *auth.APIKey
	router *mux.Router
	tasks  *services.WorkerTaskService
	sender *fakeSender
}

func newWorkerAPI(t *testing.T) *workerAPI {
	cfg := &config.Config{WorkerTasks: config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 3, TakeTimeout: time.Hour}}
	repo := repositories.NewMemoryWorkerTaskRepository(func(workflow.ID) bool { return false })
	api := &workerAPI{t: t, router: mux.NewRouter(), sender: &fakeSender{}}
	api.tasks = services.NewWorkerTaskService(cfg, repo, nil, objectstore.NewMemoryObjectStore(), secrets.NewMemorySecretStore(), runwait.NewHub())
	process := workerProcess{node: workerNode{fakeSender: api.sender}}
	take, task := &WorkerTakeHandler{tasks: api.tasks}, &WorkerTaskHandler{tasks: api.tasks}
	take.Process, task.Process = process, process
	api.router.HandleFunc("/v1/worker/take", func(w http.ResponseWriter, r *http.Request) { _ = take.HandlePost(gen.PID{}, w, r) })
	api.router.HandleFunc("/v1/worker/tasks/{taskID}/{action}", func(w http.ResponseWriter, r *http.Request) { _ = task.HandlePost(gen.PID{}, w, r) })

	require.NoError(t, api.tasks.Enqueue(t.Context(), api.sender, &workertask.Task{
		WorkflowID: "wf-1", ExecID: "exec-1", PackageID: "acme/erp", FunctionID: "find",
	}, map[string]any{"order": "7"}))
	api.sender.sent = 0
	return api
}

func (a *workerAPI) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/worker/"+path, strings.NewReader(body))
	if a.key != nil {
		r = r.WithContext(context.WithValue(r.Context(), apiKeyContextKey{}, a.key))
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, r)
	return w
}

func (a *workerAPI) take() dtos.WorkerTaskDTO {
	a.t.Helper()
	w := a.post("take", `{"packageId":"acme/erp"}`)
	require.Equal(a.t, http.StatusOK, w.Code, w.Body.String())
	var reply dtos.TakeWorkerTasksResponse
	require.NoError(a.t, json.Unmarshal(w.Body.Bytes(), &reply))
	require.Len(a.t, reply.Tasks, 1)
	return reply.Tasks[0]
}

func TestWorkerHandlers_TakeRenewAndFinish(t *testing.T) {
	api := newWorkerAPI(t)

	task := api.take()
	assert.Equal(t, map[string]any{"order": "7"}, task.Input)
	assert.Equal(t, 1, task.Delivery)
	assert.Equal(t, http.StatusOK, api.post("tasks/"+task.TaskID+"/heartbeat", `{"leaseToken":"`+task.LeaseToken+`","lease":"5m"}`).Code)
	assert.Equal(t, http.StatusOK, api.post("tasks/"+task.TaskID+"/result", `{"leaseToken":"`+task.LeaseToken+`","data":{"total":9}}`).Code)

	assert.Equal(t, 1, api.sender.sent, "the workflow got the result")
	assert.Contains(t, api.post("take", `{"packageId":"acme/erp"}`).Body.String(), `"tasks":[]`)
}

func TestWorkerHandlers_ReleaseGivesTheStepBack(t *testing.T) {
	api := newWorkerAPI(t)
	task := api.take()

	assert.Equal(t, http.StatusOK, api.post("tasks/"+task.TaskID+"/release", `{"leaseToken":"`+task.LeaseToken+`"}`).Code)

	assert.Equal(t, 1, api.take().Delivery, "a step given back does not count as delivered")
}

func TestWorkerHandlers_Refusals(t *testing.T) {
	tests := []struct {
		name, path, body string
		wantStatus       int
		wantCode         string
	}{
		{"no package", "take", `{}`, http.StatusBadRequest, BadRequest},
		{"bad body", "take", `[`, http.StatusBadRequest, BadRequest},
		{"bad wait", "take", `{"packageId":"acme/erp","wait":"soon"}`, http.StatusBadRequest, BadRequest},
		{"bad lease", "take", `{"packageId":"acme/erp","lease":"-1s"}`, http.StatusBadRequest, BadRequest},
		{"long name", "take", `{"packageId":"acme/erp","worker":"` + strings.Repeat("w", 200) + `"}`, http.StatusBadRequest, BadRequest},
		{"unknown task", "tasks/999/result", `{}`, http.StatusNotFound, EntityNotFound},
		{"task that is no number", "tasks/abc/result", `{}`, http.StatusNotFound, EntityNotFound},
		{"wrong lease", "tasks/{id}/result", `{"leaseToken":"guess"}`, http.StatusConflict, LeaseLost},
		{"no lease", "tasks/{id}/heartbeat", `{}`, http.StatusConflict, LeaseLost},
		{"bad status", "tasks/{id}/result", `{"leaseToken":"{lease}","status":"waiting"}`, http.StatusBadRequest, BadRequest},
		{"file that is not in the input", "tasks/{id}/result", `{"leaseToken":"{lease}","files":[{"file":"x.csv","contentBase64":"YQ=="}]}`, http.StatusBadRequest, BadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newWorkerAPI(t)
			task := api.take()
			values := strings.NewReplacer("{id}", task.TaskID, "{lease}", task.LeaseToken)

			w := api.post(values.Replace(tt.path), values.Replace(tt.body))

			assert.Equal(t, tt.wantStatus, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"`+tt.wantCode+`"`)
			assert.Zero(t, api.sender.sent)
		})
	}
}

func TestWorkerHandlers_AKeyWorksOnlyForItsPackages(t *testing.T) {
	erp := &auth.APIKey{Scopes: []auth.Scope{auth.ScopeWorker}, Packages: []string{"acme/erp"}}
	crm := &auth.APIKey{Scopes: []auth.Scope{auth.ScopeWorker}, Packages: []string{"acme/crm"}}
	api := newWorkerAPI(t)

	api.key = crm
	assert.Equal(t, http.StatusForbidden, api.post("take", `{"packageId":"acme/erp"}`).Code)
	api.key = erp
	task := api.take()
	api.key = crm
	for _, action := range []string{"heartbeat", "result", "release"} {
		w := api.post("tasks/"+task.TaskID+"/"+action, `{"leaseToken":"`+task.LeaseToken+`"}`)
		assert.Equal(t, http.StatusForbidden, w.Code, action)
	}
	api.key = &auth.APIKey{Scopes: []auth.Scope{auth.ScopeWrite}}
	assert.Equal(t, http.StatusOK, api.post("tasks/"+task.TaskID+"/result", `{"leaseToken":"`+task.LeaseToken+`"}`).Code)
}
