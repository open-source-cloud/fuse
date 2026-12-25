package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
)

func TestAgentMemoryHandler_ShowsAndDeletes(t *testing.T) {
	store := agents.NewMemoryStore()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	key := agents.MemoryKey{Environment: "prod", SchemaID: "support", ID: "ana@example.com"}
	elsewhere := agents.MemoryKey{Environment: "test", SchemaID: "support", ID: "ana@example.com"}
	require.NoError(t, store.Remember(context.Background(), key, []agents.Memory{
		{EventID: "1", Author: "user", At: at, Text: "hi"}, {EventID: "2", Author: "fuse_agent", At: at.Add(time.Second), Text: "hello"},
	}))
	require.NoError(t, store.Remember(context.Background(), elsewhere, []agents.Memory{{EventID: "3", Author: "user", At: at, Text: "a test"}}))
	h := &AgentMemoryHandler{memories: store, defaultEnvironment: "prod"}
	h.Process = quietProcess{}
	call := func(handle func(gen.PID, http.ResponseWriter, *http.Request) error, id, query string) (int, string) {
		w := httptest.NewRecorder()
		r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/x"+query, nil), map[string]string{"schemaID": "support", "memoryID": id})
		require.NoError(t, handle(gen.PID{}, w, r))
		return w.Code, w.Body.String()
	}

	status, body := call(h.HandleGet, key.ID, "")
	assert.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"items":[{"role":"assistant","text":"hello","at":"2026-12-24T12:00:01Z"},{"role":"user","text":"hi","at":"2026-12-24T12:00:00Z"}]}`, body)

	status, _ = call(h.HandleDelete, key.ID, "")
	assert.Equal(t, http.StatusNoContent, status)
	_, body = call(h.HandleGet, key.ID, "")
	assert.JSONEq(t, `{"items":[]}`, body)
	_, body = call(h.HandleGet, key.ID, "?environment=test")
	assert.Contains(t, body, "a test", "another environment keeps its own")

	status, _ = call(h.HandleGet, strings.Repeat("a", 129), "")
	assert.Equal(t, http.StatusBadRequest, status)
}

type quietLog struct{ awakeablesLog }

func (quietLog) Info(string, ...any) {}

type quietProcess struct{ gen.Process }

func (quietProcess) Log() gen.Log { return quietLog{} }
