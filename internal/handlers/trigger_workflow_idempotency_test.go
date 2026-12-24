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
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlappingStore answers Check as a request sees it when an equal request is still being handled.
type overlappingStore struct{ idempotency.Store }

func (overlappingStore) Check(string) (string, bool) { return "", false }

// brokenProcess cannot reach the workflow supervisor.
type brokenProcess struct{ recordingProcess }

func (*brokenProcess) Send(any, any) error { return errors.New("supervisor unavailable") }

func postTrigger(t *testing.T, process gen.Process, store idempotency.Store) *httptest.ResponseRecorder {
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
	}
	h.Process = process
	w := httptest.NewRecorder()
	body := `{"schemaID":"` + schema.ID + `","idempotencyKey":"key-1"}`
	require.NoError(t, h.HandlePost(gen.PID{}, w, httptest.NewRequest(http.MethodPost, "/v1/workflows/trigger", strings.NewReader(body))))
	return w
}

func TestTriggerWorkflowHandler_HandlePost_OverlappingRequestsStartOneWorkflow(t *testing.T) {
	process := &recordingProcess{}
	store := overlappingStore{idempotency.NewMemoryStore(t.Context())}

	var first, second dtos.TriggerWorkflowResponse
	require.NoError(t, json.Unmarshal(postTrigger(t, process, store).Body.Bytes(), &first))
	require.NoError(t, json.Unmarshal(postTrigger(t, process, store).Body.Bytes(), &second))

	assert.Len(t, process.sent, 1)
	assert.False(t, first.Deduplicated)
	assert.True(t, second.Deduplicated)
	assert.Equal(t, first.WorkflowID, second.WorkflowID)
}

func TestTriggerWorkflowHandler_HandlePost_FailedSendReleasesTheKey(t *testing.T) {
	store := idempotency.NewMemoryStore(t.Context())

	w := postTrigger(t, &brokenProcess{}, store)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	_, used := store.Check("key-1")
	assert.False(t, used)
}
