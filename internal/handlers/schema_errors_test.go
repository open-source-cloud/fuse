package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// silentLog drops every log line. Levels the handlers do not use panic on the nil interface.
type silentLog struct{ gen.Log }

func (silentLog) Info(string, ...any)    {}
func (silentLog) Warning(string, ...any) {}
func (silentLog) Error(string, ...any)   {}
func (silentLog) Debug(string, ...any)   {}

// recordingProcess stands in for the actor process and keeps the messages a handler sends.
type recordingProcess struct {
	gen.Process
	sent []any
}

func (p *recordingProcess) Log() gen.Log { return silentLog{} }

func (p *recordingProcess) Send(_ any, message any) error {
	p.sent = append(p.sent, message)
	return nil
}

func newTestGraphService(t *testing.T) services.GraphService {
	t.Helper()
	return newTestGraphServiceOn(t, repositories.NewMemoryGraphRepository())
}

func newTestGraphServiceOn(t *testing.T, repo repositories.GraphRepository) services.GraphService {
	t.Helper()
	pkgRegistry := packages.NewPackageRegistry()
	pkgSvc := services.NewPackageService(repositories.NewMemoryPackageRepository(), pkgRegistry,
		packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil))
	require.NoError(t, pkgSvc.RegisterInternalPackages())
	return services.NewGraphService(repo, pkgRegistry)
}

func decodeError(t *testing.T, w *httptest.ResponseRecorder) dtos.ErrorResponse {
	t.Helper()
	var resp dtos.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func TestTriggerWorkflowHandler_HandlePost_SchemaLookup(t *testing.T) {
	graphService := newTestGraphService(t)
	schema := mocks.SmallTestGraphSchema()
	_, err := graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)

	tests := []struct {
		name     string
		schemaID string
		wantCode int
		wantSent int
	}{
		{name: "a saved schema starts a workflow", schemaID: schema.ID, wantCode: http.StatusOK, wantSent: 1},
		{name: "an unknown schema starts nothing", schemaID: "does-not-exist", wantCode: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			process := &recordingProcess{}
			store := idempotency.NewMemoryStore(t.Context())
			h := &TriggerWorkflowHandler{
				idempotencyStore:   store,
				idempotencyTTL:     time.Hour,
				defaultEnvironment: "default",
				environmentService: services.NewEnvironmentService(repositories.NewMemoryEnvironmentRepository()),
				graphService:       graphService,
				acceptor:           newTestAcceptor(graphService, repositories.NewMemoryWorkflowRepository()),
			}
			h.Process = process
			body := `{"schemaID":"` + tt.schemaID + `","idempotencyKey":"key-1"}`
			w := httptest.NewRecorder()

			// Act
			err := h.HandlePost(gen.PID{}, w, httptest.NewRequest(http.MethodPost, "/v1/workflows/trigger", strings.NewReader(body)))

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.wantCode, w.Code)
			assert.Len(t, process.sent, tt.wantSent)
			_, keyUsed := store.Check("key-1")
			assert.Equal(t, tt.wantSent == 1, keyUsed, "a failed trigger must not use up its idempotency key")
			if tt.wantCode == http.StatusNotFound {
				assert.Equal(t, EntityNotFound, decodeError(t, w).Code)
			}
		})
	}
}

func TestWorkflowSchemaHandler_HandleGet_MissingSchema(t *testing.T) {
	// Arrange
	h := &WorkflowSchemaHandler{graphService: newTestGraphService(t)}
	h.Process = &recordingProcess{}
	r := mux.SetURLVars(httptest.NewRequest(http.MethodGet, "/v1/schemas/does-not-exist", nil),
		map[string]string{"schemaID": "does-not-exist"})
	w := httptest.NewRecorder()

	// Act
	err := h.HandleGet(gen.PID{}, w, r)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, EntityNotFound, decodeError(t, w).Code)
}

func TestWorkflowSchemaHandler_HandlePut_UnknownFunction(t *testing.T) {
	tests := []struct {
		name     string
		function string
	}{
		{name: "unknown package", function: "fuse/pkg/system/wait"},
		{name: "unknown function of a known package", function: "system/nope"},
		{name: "no package", function: "wait"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := &WorkflowSchemaHandler{graphService: newTestGraphService(t)}
			h.Process = &recordingProcess{}
			body := `{"id":"s1","name":"s1",` +
				`"nodes":[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"approval","function":"` + tt.function + `"}],` +
				`"edges":[{"id":"e1","from":"start","to":"approval"}]}`
			r := mux.SetURLVars(httptest.NewRequest(http.MethodPut, "/v1/schemas/s1", strings.NewReader(body)),
				map[string]string{"schemaID": "s1"})
			w := httptest.NewRecorder()

			// Act
			err := h.HandlePut(gen.PID{}, w, r)

			// Assert
			require.NoError(t, err)
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, decodeError(t, w).Message, `node "approval"`)
			assert.Contains(t, decodeError(t, w).Message, tt.function)
		})
	}
}

func TestWorkflowSchemaHandler_HandlePut_NullItems(t *testing.T) {
	const nodeA, nodeB = `{"id":"a","function":"fuse/pkg/debug/nil"}`, `{"id":"b","function":"fuse/pkg/debug/nil"}`
	const edge = `{"id":"e","from":"a","to":"b"}`
	schemaOf := func(nodes, edges string) string {
		return `{"id":"s1","name":"s1","nodes":[` + nodes + `],"edges":[` + edges + `]}`
	}
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "null first node", body: schemaOf("null,"+nodeA+","+nodeB, edge), want: "Nodes[0]"},
		{name: "null last node", body: schemaOf(nodeA+","+nodeB+",null", edge), want: "Nodes[2]"},
		{name: "null edge", body: schemaOf(nodeA+","+nodeB, edge+",null"), want: "Edges[1]"},
		{name: "null schema", body: "null", want: "must be a JSON object"},
	}
	for _, tt := range tests {
		for _, saved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, saved before: %t", tt.name, saved), func(t *testing.T) {
				// Arrange
				h := &WorkflowSchemaHandler{graphService: newTestGraphService(t)}
				h.Process = &recordingProcess{}
				put := func(body string) *httptest.ResponseRecorder {
					r := mux.SetURLVars(httptest.NewRequest(http.MethodPut, "/v1/schemas/s1", strings.NewReader(body)),
						map[string]string{"schemaID": "s1"})
					w := httptest.NewRecorder()
					require.NoError(t, h.HandlePut(gen.PID{}, w, r))
					return w
				}
				if saved {
					require.Equal(t, http.StatusOK, put(schemaOf(nodeA+","+nodeB, edge)).Code)
				}

				// Act
				w := put(tt.body)

				// Assert
				assert.Equal(t, http.StatusBadRequest, w.Code)
				assert.Contains(t, w.Body.String(), tt.want)
				graph, err := h.graphService.FindByID("s1")
				if !saved {
					assert.Error(t, err)
					return
				}
				require.NoError(t, err)
				assert.Len(t, graph.Schema().Nodes, 2, "the saved schema stays as it was")
			})
		}
	}
}

func TestWorkflowSchemaHandler_HandlePut_Comment(t *testing.T) {
	const schema = `{"name":"s1","nodes":[{"id":"a","function":"fuse/pkg/debug/nil"}],"edges":[{"id":"e","from":"a","to":"a"}]}`
	tests := []struct {
		name    string
		comment string
		want    int
	}{
		{name: "none", want: http.StatusOK},
		{name: "longest", comment: strings.Repeat("ç", maxVersionComment), want: http.StatusOK},
		{name: "too long", comment: strings.Repeat("a", maxVersionComment+1), want: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			service := newTestGraphService(t)
			h := &WorkflowSchemaHandler{graphService: service}
			h.Process = &recordingProcess{}
			r := httptest.NewRequest(http.MethodPut, "/v1/schemas/s1?comment="+url.QueryEscape(tt.comment), strings.NewReader(schema))
			r = mux.SetURLVars(r, map[string]string{"schemaID": "s1"})
			w := httptest.NewRecorder()

			// Act
			err := h.HandlePut(gen.PID{}, w, r)

			// Assert
			require.NoError(t, err)
			require.Equal(t, tt.want, w.Code)
			versions, err := service.ListVersions("s1")
			if tt.want != http.StatusOK {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, versions, 1)
			assert.Equal(t, tt.comment, versions[0].Comment)
		})
	}
}
