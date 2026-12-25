package handlers

import (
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
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type replayAPI struct {
	workflows repositories.WorkflowRepository
	replays   repositories.ReplayRepository
	service   services.ReplayService
	store     idempotency.Store
	process   *recordingProcess
	source    string
}

func newReplayAPI(t *testing.T) *replayAPI {
	t.Helper()
	graphs := newTestGraphService(t)
	schema := mocks.SmallTestGraphSchema()
	graph, err := graphs.Upsert(schema.ID, schema)
	require.NoError(t, err)
	workflows, journals := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryJournalRepository()
	wf := internalworkflow.New(workflow.NewID(), graph, "default")
	wf.Trigger()
	wf.SetState(internalworkflow.StateError)
	require.NoError(t, workflows.Create(wf))
	require.NoError(t, journals.Append(wf.ID().String(), wf.Journal().Entries()...))
	replays := repositories.NewMemoryReplayRepository(workflows, journals)
	return &replayAPI{
		workflows: workflows, replays: replays, process: &recordingProcess{}, source: wf.ID().String(),
		service: services.NewReplayService(graphs, workflows, journals, replays, nil),
		store:   idempotency.NewMemoryStore(t.Context()),
	}
}

func (a *replayAPI) replayOne(t *testing.T, id, body string) (int, dtos.ReplayWorkflowResponse) {
	t.Helper()
	h := &ReplayWorkflowHandler{replays: a.service, acceptor: newTestAcceptor(nil, a.workflows), idempotencyStore: a.store, idempotencyTTL: time.Hour}
	h.Process = a.process
	return serveReplay[dtos.ReplayWorkflowResponse](t, h.HandlePost, map[string]string{"workflowID": id}, "/", body)
}

func (a *replayAPI) replayMany(t *testing.T, body string) (int, dtos.CreateReplayBatchResponse) {
	t.Helper()
	h := &ReplayBatchesHandler{replays: a.service, replayRepo: a.replays, idempotencyStore: a.store, idempotencyTTL: time.Hour}
	h.Process = a.process
	return serveReplay[dtos.CreateReplayBatchResponse](t, h.HandlePost, nil, "/", body)
}

func serveReplay[T any](
	t *testing.T, handle func(gen.PID, http.ResponseWriter, *http.Request) error, vars map[string]string, url, body string,
) (int, T) {
	t.Helper()
	w := httptest.NewRecorder()
	r := mux.SetURLVars(httptest.NewRequest(http.MethodPost, url, strings.NewReader(body)), vars)
	require.NoError(t, handle(gen.PID{}, w, r))
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	return w.Code, out
}

func TestReplayWorkflowHandler_StartsANewExecution(t *testing.T) {
	api := newReplayAPI(t)

	code, res := api.replayOne(t, api.source, "")

	assert.Equal(t, http.StatusAccepted, code)
	assert.NotEqual(t, api.source, res.WorkflowID)
	assert.True(t, api.workflows.Exists(res.WorkflowID))
	require.Len(t, api.process.sent, 1)
	trigger, err := api.process.sent[0].(messaging.Message).TriggerWorkflowMessage()
	require.NoError(t, err)
	assert.Equal(t, res.WorkflowID, trigger.WorkflowID.String())
	get := &GetWorkflowHandler{workflowRepo: api.workflows, replayRepo: api.replays, ends: repositories.NewMemoryRunEndRepository(), spent: repositories.NewMemorySpendRepository()}
	get.Process = api.process
	_, status := serveReplay[dtos.GetWorkflowResponse](t, get.HandleGet, map[string]string{"workflowID": res.WorkflowID}, "/", "")
	assert.Equal(t, api.source, status.ReplayOf)
}

func TestReplayWorkflowHandler_DryRunChangesNothing(t *testing.T) {
	api := newReplayAPI(t)

	code, res := api.replayOne(t, api.source, `{"dryRun":true,"idempotencyKey":"k"}`)

	assert.Equal(t, http.StatusOK, code)
	assert.Empty(t, res.WorkflowID)
	assert.NotEmpty(t, res.Run)
	assert.Empty(t, api.process.sent)
	_, res = api.replayOne(t, api.source, `{"idempotencyKey":"k"}`)
	assert.False(t, res.Deduplicated, "the dry run did not use the key")
}

func TestReplayWorkflowHandler_SameKeyStartsOne(t *testing.T) {
	api := newReplayAPI(t)

	_, first := api.replayOne(t, api.source, `{"idempotencyKey":"k"}`)
	code, second := api.replayOne(t, api.source, `{"idempotencyKey":"k"}`)

	assert.Equal(t, http.StatusOK, code)
	assert.True(t, second.Deduplicated)
	assert.Equal(t, first.WorkflowID, second.WorkflowID)
	assert.Len(t, api.process.sent, 1)
}

func TestReplayWorkflowHandler_KeyOfAReplayThatWasNeverSaved(t *testing.T) {
	api := newReplayAPI(t)
	claimed := workflow.NewID().String()
	require.NoError(t, api.store.Set("replay:"+api.source+":k", claimed, time.Hour))

	code, first := api.replayOne(t, api.source, `{"idempotencyKey":"k"}`)
	_, second := api.replayOne(t, api.source, `{"idempotencyKey":"k"}`)

	assert.Equal(t, http.StatusAccepted, code)
	assert.Equal(t, claimed, first.WorkflowID)
	assert.True(t, api.workflows.Exists(claimed))
	assert.True(t, second.Deduplicated)
	assert.Len(t, api.process.sent, 1)
}

func TestReplayWorkflowHandler_Refuses(t *testing.T) {
	api := newReplayAPI(t)
	for name, tc := range map[string]struct {
		id, body string
		want     int
	}{
		"missing execution": {"missing", "", http.StatusNotFound},
		"misspelled option": {api.source, `{"fromStep":"logic-sum"}`, http.StatusBadRequest},
		"unknown step":      {api.source, `{"fromNode":"missing"}`, http.StatusBadRequest},
		"broken body":       {api.source, `{`, http.StatusBadRequest},
	} {
		code, _ := api.replayOne(t, tc.id, tc.body)
		assert.Equal(t, tc.want, code, name)
	}
	assert.Empty(t, api.process.sent)
}

func TestReplayBatchHandlers(t *testing.T) {
	api := newReplayAPI(t)

	code, plan := api.replayMany(t, `{"schemaId":"test","status":"error","dryRun":true}`)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, []string{api.source}, plan.WorkflowIDs)
	assert.Empty(t, plan.BatchID)

	code, created := api.replayMany(t, `{"schemaId":"test","status":"error"}`)
	assert.Equal(t, http.StatusAccepted, code)
	assert.Equal(t, []any{messaging.Message{Type: messaging.RunReplays}}, api.process.sent)

	vars := map[string]string{"batchID": created.BatchID}
	get := &ReplayBatchHandler{replayRepo: api.replays}
	get.Process = api.process
	code, batch := serveReplay[dtos.ReplayBatchResponse](t, get.HandleGet, vars, "/", "")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "running", batch.State)
	assert.Equal(t, "1", batch.Options.Version)
	assert.Equal(t, dtos.ReplayBatchCounts{Pending: 1}, batch.Counts)
	assert.Equal(t, []dtos.ReplayBatchItem{{Position: 1, SourceWorkflowID: api.source, Status: "pending"}}, batch.Items)

	cancel := &CancelReplayBatchHandler{replayRepo: api.replays}
	cancel.Process = api.process
	code, state := serveReplay[dtos.CancelReplayBatchResponse](t, cancel.HandlePost, vars, "/", "")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "cancelled", state.State)
	_, batch = serveReplay[dtos.ReplayBatchResponse](t, get.HandleGet, vars, "/", "")
	assert.Equal(t, dtos.ReplayBatchCounts{NotStarted: 1}, batch.Counts)

	code, _ = serveReplay[dtos.ReplayBatchResponse](t, get.HandleGet, map[string]string{"batchID": "missing"}, "/", "")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = serveReplay[dtos.CancelReplayBatchResponse](t, cancel.HandlePost, map[string]string{"batchID": "missing"}, "/", "")
	assert.Equal(t, http.StatusNotFound, code)
}

func TestReplayBatchesHandler_Refuses(t *testing.T) {
	api := newReplayAPI(t)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"no schema":             {`{}`, http.StatusBadRequest},
		"missing schema":        {`{"schemaId":"missing"}`, http.StatusNotFound},
		"IDs and a filter":      {`{"schemaId":"test","workflowIds":["a"],"status":"error"}`, http.StatusBadRequest},
		"status that is open":   {`{"schemaId":"test","status":"running"}`, http.StatusBadRequest},
		"nothing matches":       {`{"schemaId":"test","status":"finished"}`, http.StatusBadRequest},
		"misspelled option":     {`{"schemaId":"test","state":"error"}`, http.StatusBadRequest},
		"period without a base": {`{"schemaId":"test","from":"2026-12-01T00:00:00Z"}`, http.StatusBadRequest},
	} {
		code, _ := api.replayMany(t, tc.body)
		assert.Equal(t, tc.want, code, name)
	}
	assert.Empty(t, api.process.sent)
}

func TestReplayItemStatus(t *testing.T) {
	for want, state := range map[string]string{
		"running": "sleeping", "finished": "finished", "failed": "error", "cancelled": "cancelled", "deleted": "",
	} {
		assert.Equal(t, want, replayItemStatus(repositories.ReplayItemStarted, state))
	}
	assert.Equal(t, "skipped", replayItemStatus(repositories.ReplayItemSkipped, ""))
	assert.Equal(t, "pending", replayItemStatus(repositories.ReplayItemClaimed, ""))
}
