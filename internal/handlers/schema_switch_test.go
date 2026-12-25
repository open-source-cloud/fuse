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

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// telegramCalls records the triggers a handler passes to the Telegram sync.
type telegramCalls struct {
	calls [][2]*internalworkflow.TriggerConfig
}

func (c *telegramCalls) Sync(_ context.Context, before, after *internalworkflow.TriggerConfig) *dtos.TelegramWebhookResult {
	c.calls = append(c.calls, [2]*internalworkflow.TriggerConfig{before, after})
	return nil
}

// switchAPI is an engine with the workflow "child", which has a webhook.
type switchAPI struct {
	graphs    services.GraphService
	workflows repositories.WorkflowRepository
	journals  repositories.JournalRepository
	store     idempotency.Store
	switcher  services.SchemaSwitch
	telegram  *telegramCalls
	process   *recordingProcess
}

func newSwitchAPI(t *testing.T) *switchAPI {
	t.Helper()
	repo, workflows := repositories.NewMemoryGraphRepository(), repositories.NewMemoryWorkflowRepository()
	api := &switchAPI{
		graphs: newTestGraphServiceOn(t, repo), workflows: workflows, journals: repositories.NewMemoryJournalRepository(),
		store:    idempotency.NewMemoryStore(t.Context()),
		switcher: services.NewSchemaSwitch(repo, repositories.NewMemoryScheduleRepository(workflows)),
		telegram: &telegramCalls{}, process: &recordingProcess{},
	}
	api.save(t, "child", func(schema *internalworkflow.GraphSchema) {
		schema.TriggerConfig = &internalworkflow.TriggerConfig{
			Type: internalworkflow.TriggerWebhook, Webhook: &internalworkflow.WebhookConfig{Path: "/child"},
		}
	})
	return api
}

func (a *switchAPI) save(t *testing.T, id string, change func(*internalworkflow.GraphSchema)) {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = id
	change(schema)
	_, err := a.graphs.Upsert(id, schema)
	require.NoError(t, err)
}

func (a *switchAPI) call(
	t *testing.T, handle func(gen.PID, http.ResponseWriter, *http.Request) error, url, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, url, strings.NewReader(body)), map[string]string{"schemaID": "child", "workflowID": "wf-1"})
	require.NoError(t, handle(gen.PID{}, w, r))
	return w
}

func (a *switchAPI) disable(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := &DisableSchemaHandler{schemaSwitchHandler{graphs: a.graphs, schemaSwitch: a.switcher, telegram: a.telegram}}
	h.Process = a.process
	return a.call(t, h.HandlePost, "/", body)
}

func (a *switchAPI) enable(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	h := &EnableSchemaHandler{schemaSwitchHandler{graphs: a.graphs, schemaSwitch: a.switcher, telegram: a.telegram}}
	h.Process = a.process
	return a.call(t, h.HandlePost, "/", "")
}

func (a *switchAPI) remove(t *testing.T, query string) *httptest.ResponseRecorder {
	t.Helper()
	h := &WorkflowSchemaHandler{graphService: a.graphs, schemaSwitch: a.switcher, telegram: a.telegram}
	h.Process = a.process
	return a.call(t, h.HandleDelete, "/"+query, "")
}

func (a *switchAPI) trigger(t *testing.T, key string) *httptest.ResponseRecorder {
	t.Helper()
	h := &TriggerWorkflowHandler{
		idempotencyStore: a.store, idempotencyTTL: time.Hour, defaultEnvironment: "default",
		environmentService: services.NewEnvironmentService(repositories.NewMemoryEnvironmentRepository()),
		graphService:       a.graphs, acceptor: newTestAcceptor(a.graphs, a.workflows),
	}
	h.Process = a.process
	return a.call(t, h.HandlePost, "/", `{"schemaID":"child","idempotencyKey":"`+key+`"}`)
}

func (a *switchAPI) retryFromScratch(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	h := &RetryWorkflowHandler{workflowRepo: a.workflows, journalRepo: a.journals, acceptor: newTestAcceptor(a.graphs, a.workflows)}
	h.Process = a.process
	return a.call(t, h.HandlePost, "/", `{"strategy":"from-scratch"}`)
}

// failedRun saves an execution of the workflow that ended with an error.
func (a *switchAPI) failedRun(t *testing.T) {
	t.Helper()
	graph, err := a.graphs.FindByID("child")
	require.NoError(t, err)
	wf := internalworkflow.New("wf-1", graph, "default")
	wf.Accept(nil)
	wf.Trigger()
	wf.SetState(internalworkflow.StateError)
	require.NoError(t, a.workflows.Create(wf))
	require.NoError(t, a.journals.Append("wf-1", wf.Journal().Entries()...))
}

func TestSchemaSwitchHandlers_DisableAndEnable(t *testing.T) {
	api := newSwitchAPI(t)

	w := api.disable(t, `{"reason":"maintenance"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	var state dtos.SchemaStateResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &state))
	assert.False(t, state.Enabled)
	assert.NotNil(t, state.DisabledAt)
	assert.Equal(t, "maintenance", state.DisableReason)
	assert.Len(t, api.process.sent, 1, "the scheduler hears of it now")

	w = api.enable(t)
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	assert.JSONEq(t, `{"schemaId":"child","enabled":true,"usedBy":[]}`, w.Body.String())

	require.Len(t, api.telegram.calls, 2)
	assert.NotNil(t, api.telegram.calls[0][0])
	assert.Nil(t, api.telegram.calls[0][1], "a webhook of a workflow that is off is removed")
	assert.Nil(t, api.telegram.calls[1][0])
	assert.NotNil(t, api.telegram.calls[1][1], "and set again")
}

func TestSchemaSwitchHandlers_BadRequests(t *testing.T) {
	api := newSwitchAPI(t)

	assert.Equal(t, http.StatusOK, api.disable(t, "").Code, "the body is optional")
	assert.Equal(t, http.StatusBadRequest, api.disable(t, "{").Code)
	assert.Equal(t, http.StatusBadRequest, api.disable(t, `{"reason":"`+strings.Repeat("a", 501)+`"}`).Code)
	assert.Equal(t, http.StatusBadRequest, api.remove(t, "?force=maybe").Code)
	require.Equal(t, http.StatusOK, api.remove(t, "").Code)
	assert.Equal(t, http.StatusNotFound, api.disable(t, "").Code)
	assert.Equal(t, http.StatusNotFound, api.enable(t).Code)
	assert.Equal(t, http.StatusNotFound, api.remove(t, "").Code)
}

func TestWorkflowSchemaHandler_HandleDelete_InUse(t *testing.T) {
	api := newSwitchAPI(t)
	api.save(t, "parent", func(schema *internalworkflow.GraphSchema) {
		schema.Nodes = append(schema.Nodes, &internalworkflow.NodeSchema{ID: "sub", Function: system.SubWorkflowFullFunctionID})
		schema.Edges = append(schema.Edges, &internalworkflow.EdgeSchema{ID: "to-sub", From: "logic-sum", To: "sub", Input: []internalworkflow.InputMapping{
			{Source: internalworkflow.SourceSchema, Value: "child", MapTo: "schemaId"},
		}})
	})

	w := api.remove(t, "")
	require.Equal(t, http.StatusConflict, w.Code)
	refused := decodeError(t, w)
	assert.Equal(t, WorkflowInUse, refused.Code)
	assert.Equal(t, []string{"parent"}, refused.Fields)

	assert.Equal(t, http.StatusOK, api.remove(t, "?force=true").Code)
}

func TestClosedSchema_StartsNothingNew(t *testing.T) {
	for name, tt := range map[string]struct {
		close func(*switchAPI) int
		want  int
		code  string
	}{
		"turned off": {func(a *switchAPI) int { return a.disable(t, "").Code }, http.StatusConflict, WorkflowDisabled},
		"deleted":    {func(a *switchAPI) int { return a.remove(t, "").Code }, http.StatusNotFound, EntityNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange: one request was answered before, and one node stopped before it saved its run
			api := newSwitchAPI(t)
			api.failedRun(t)
			require.Equal(t, http.StatusOK, api.trigger(t, "answered").Code)
			neverSaved := workflow.NewID().String()
			require.NoError(t, api.store.Set("never-saved", neverSaved, time.Hour))
			require.Equal(t, http.StatusOK, tt.close(api))
			api.process.sent = nil

			// Act and assert
			for _, w := range []*httptest.ResponseRecorder{api.trigger(t, "new"), api.trigger(t, "never-saved"), api.retryFromScratch(t)} {
				assert.Equal(t, tt.want, w.Code)
				assert.Equal(t, tt.code, decodeError(t, w).Code)
			}
			assert.False(t, api.workflows.Exists(neverSaved))
			_, _, err := (&WebhookHandler{graphService: api.graphs}).resolveWebhook("/child", http.MethodPost)
			assert.Error(t, err, "its webhook is free for another workflow")
			assert.Empty(t, api.process.sent)

			var again dtos.TriggerWorkflowResponse
			require.NoError(t, json.Unmarshal(api.trigger(t, "answered").Body.Bytes(), &again))
			assert.True(t, again.Deduplicated, "a run that exists is still found by its key")
		})
	}
}

func TestReplay_OfADeletedSchema(t *testing.T) {
	api := newSwitchAPI(t)
	api.failedRun(t)
	require.Equal(t, http.StatusOK, api.remove(t, "").Code)
	replays := repositories.NewMemoryReplayRepository(api.workflows, api.journals)
	h := &ReplayWorkflowHandler{
		replays:  services.NewReplayService(api.graphs, api.workflows, api.journals, replays, nil),
		acceptor: newTestAcceptor(api.graphs, api.workflows), idempotencyStore: api.store, idempotencyTTL: time.Hour,
	}
	h.Process = api.process

	w := api.call(t, h.HandlePost, "/", "")

	assert.Equal(t, http.StatusAccepted, w.Code, w.Body)
}
