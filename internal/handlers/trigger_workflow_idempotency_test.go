package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlappingStore answers Check as a request sees it when an equal request is still being handled.
type overlappingStore struct{ idempotency.Store }

func (overlappingStore) Check(string) (string, bool) { return "", false }

// brokenProcess cannot reach the workflow supervisor.
type brokenProcess struct{ recordingProcess }

func (*brokenProcess) Send(any, any) error { return errors.New("supervisor unavailable") }

// brokenWorkflows cannot save a workflow.
type brokenWorkflows struct {
	repositories.WorkflowRepository
}

func (brokenWorkflows) CreateClaimed(*internalworkflow.Workflow, string) error {
	return errors.New("database unavailable")
}

func newTestAcceptor(graphs services.GraphService, workflows repositories.WorkflowRepository) services.WorkflowAcceptor {
	return services.NewWorkflowAcceptor(&config.Config{Environment: "default"}, graphs, workflows, services.NewAcceptedWorkflows())
}

func postTrigger(t *testing.T, process gen.Process, store idempotency.Store, workflows repositories.WorkflowRepository) *httptest.ResponseRecorder {
	t.Helper()
	graphService := newTestGraphService(t)
	schema := mocks.SmallTestGraphSchema()
	_, err := graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)
	h := &TriggerWorkflowHandler{
		idempotencyStore:   store,
		idempotencyTTL:     time.Hour,
		defaultEnvironment: "default",
		environmentService: services.NewEnvironmentService(repositories.NewMemoryEnvironmentRepository()),
		graphService:       graphService,
		acceptor:           newTestAcceptor(graphService, workflows),
	}
	h.Process = process
	w := httptest.NewRecorder()
	body := `{"schemaID":"` + schema.ID + `","idempotencyKey":"key-1","input":{"orderId":"42"}}`
	require.NoError(t, h.HandlePost(gen.PID{}, w, httptest.NewRequest(http.MethodPost, "/v1/workflows/trigger", strings.NewReader(body))))
	return w
}

func TestTriggerWorkflowHandler_HandlePost_OverlappingRequestsStartOneWorkflow(t *testing.T) {
	process := &recordingProcess{}
	store := overlappingStore{idempotency.NewMemoryStore(t.Context())}
	workflows := repositories.NewMemoryWorkflowRepository()

	var first, second dtos.TriggerWorkflowResponse
	require.NoError(t, json.Unmarshal(postTrigger(t, process, store, workflows).Body.Bytes(), &first))
	require.NoError(t, json.Unmarshal(postTrigger(t, process, store, workflows).Body.Bytes(), &second))

	assert.Len(t, process.sent, 1)
	assert.False(t, first.Deduplicated)
	assert.True(t, second.Deduplicated)
	assert.Equal(t, first.WorkflowID, second.WorkflowID)
}

func TestTriggerWorkflowHandler_HandlePost_NotSavedMeansNotAccepted(t *testing.T) {
	process := &recordingProcess{}
	store := idempotency.NewMemoryStore(t.Context())

	w := postTrigger(t, process, store, brokenWorkflows{repositories.NewMemoryWorkflowRepository()})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Empty(t, process.sent)
	_, used := store.Check("key-1")
	assert.False(t, used, "the client must be able to try again with the same key")
}

// The answer promises a run, so the run must exist before it, whatever happens to the message.
func TestTriggerWorkflowHandler_HandlePost_SavesTheInputBeforeItAnswers(t *testing.T) {
	workflows := repositories.NewMemoryWorkflowRepository()

	w := postTrigger(t, &brokenProcess{}, idempotency.NewMemoryStore(t.Context()), workflows)

	require.Equal(t, http.StatusOK, w.Code)
	var resp dtos.TriggerWorkflowResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	wf, err := workflows.Get(resp.WorkflowID)
	require.NoError(t, err)
	assert.Equal(t, internalworkflow.StateUntriggered, wf.State())
	input, accepted := internalworkflow.AcceptedInput(wf.Journal().Entries())
	assert.True(t, accepted)
	assert.Equal(t, map[string]any{"orderId": "42"}, input)
}

// A node can stop after it claimed the key and before it saved the run. The caller tries again on
// another one, which must not answer with a run that does not exist.
func TestTriggerWorkflowHandler_HandlePost_KeyOfARunThatWasNeverSaved(t *testing.T) {
	for name, wrap := range map[string]func(idempotency.Store) idempotency.Store{
		"claimed before the request": func(s idempotency.Store) idempotency.Store { return s },
		"claimed during the request": func(s idempotency.Store) idempotency.Store { return overlappingStore{s} },
	} {
		t.Run(name, func(t *testing.T) {
			process, workflows := &recordingProcess{}, repositories.NewMemoryWorkflowRepository()
			store := idempotency.NewMemoryStore(t.Context())
			claimed := workflow.NewID().String()
			require.NoError(t, store.Set("key-1", claimed, time.Hour))

			var first, second dtos.TriggerWorkflowResponse
			require.NoError(t, json.Unmarshal(postTrigger(t, process, wrap(store), workflows).Body.Bytes(), &first))
			require.NoError(t, json.Unmarshal(postTrigger(t, process, wrap(store), workflows).Body.Bytes(), &second))

			assert.Equal(t, claimed, first.WorkflowID)
			assert.True(t, workflows.Exists(claimed))
			assert.Len(t, process.sent, 1)
			assert.True(t, second.Deduplicated)
			assert.Equal(t, claimed, second.WorkflowID)
		})
	}
}

// lateWorkflows saves the run of an equal request right before the one it is asked to save.
type lateWorkflows struct {
	repositories.WorkflowRepository
}

func (r lateWorkflows) CreateClaimed(wf *internalworkflow.Workflow, nodeID string) error {
	if err := r.WorkflowRepository.CreateClaimed(wf, nodeID); err != nil {
		return err
	}
	return repositories.ErrWorkflowExists
}

func TestTriggerWorkflowHandler_HandlePost_AnEqualRequestSavedTheRunFirst(t *testing.T) {
	process, store := &recordingProcess{}, idempotency.NewMemoryStore(t.Context())

	w := postTrigger(t, process, store, lateWorkflows{repositories.NewMemoryWorkflowRepository()})

	var resp dtos.TriggerWorkflowResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.True(t, resp.Deduplicated)
	assert.Empty(t, process.sent, "the request that saved the run starts it")
	kept, used := store.Check("key-1")
	assert.True(t, used)
	assert.Equal(t, resp.WorkflowID, kept)
}
