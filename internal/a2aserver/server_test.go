package a2aserver_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"
	"github.com/gorilla/mux"
	"github.com/open-source-cloud/fuse/internal/a2aserver"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// graphs serves fixed schemas.
type graphs struct {
	services.GraphService
	byID map[string]*workflow.Graph
}

func (g graphs) FindByID(id string) (*workflow.Graph, error) {
	if graph, ok := g.byID[id]; ok {
		return graph, nil
	}
	return nil, repositories.ErrGraphNotFound
}

func (g graphs) GetVersionHistory(string) (*workflow.SchemaVersionHistory, error) {
	return &workflow.SchemaVersionHistory{ActiveVersion: 3}, nil
}

// engine stands in for the REST API. A test moves the started executions with its methods.
type engine struct {
	t          *testing.T
	mu         sync.Mutex
	graphs     graphs
	workflows  repositories.WorkflowRepository
	journals   repositories.JournalRepository
	awakeables repositories.AwakeableRepository
	started    map[string]string // idempotency key to workflow id
	inputs     []map[string]any
	authz      []string
	status     int // answer of every call, when set
	onStart    func(wf *workflow.Workflow)
	onResolve  func(data map[string]any)
}

func newEngine(t *testing.T, schemas ...*workflow.GraphSchema) *engine {
	t.Helper()
	e := &engine{
		t: t, graphs: graphs{byID: map[string]*workflow.Graph{}}, started: map[string]string{},
		workflows: repositories.NewMemoryWorkflowRepository(), journals: repositories.NewMemoryJournalRepository(),
		awakeables: repositories.NewMemoryAwakeableRepository(),
	}
	for _, schema := range schemas {
		graph, err := workflow.NewGraph(schema)
		require.NoError(t, err)
		e.graphs.byID[schema.ID] = graph
	}
	return e
}

func (e *engine) register(router *mux.Router) {
	handle := func(path string, fn func(vars map[string]string, body map[string]any) any) {
		router.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.authz = append(e.authz, r.Header.Get("Authorization"))
			if e.status != 0 {
				w.WriteHeader(e.status)
				_, _ = io.WriteString(w, `{"message":"secret detail"}`)
				return
			}
			var body map[string]any
			assert.NoError(e.t, json.NewDecoder(r.Body).Decode(&body))
			assert.NoError(e.t, json.NewEncoder(w).Encode(fn(mux.Vars(r), body)))
		}).Methods(http.MethodPost)
	}
	handle("/v1/workflows/trigger", e.trigger)
	handle("/v1/workflows/{id}/cancel", func(vars map[string]string, _ map[string]any) any {
		wf, err := e.workflows.Get(vars["id"])
		assert.NoError(e.t, err)
		wf.SetState(workflow.StateCancelled)
		return map[string]any{}
	})
	handle("/v1/awakeables/{id}/resolve", func(vars map[string]string, body map[string]any) any {
		data, _ := body["data"].(map[string]any)
		assert.NoError(e.t, e.awakeables.Resolve(vars["id"], data))
		e.onResolve(data)
		return map[string]any{}
	})
}

func (e *engine) trigger(_ map[string]string, body map[string]any) any {
	key, _ := body["idempotencyKey"].(string)
	if id, ok := e.started[key]; ok {
		return map[string]any{"workflowId": id, "deduplicated": true}
	}
	id := pkgworkflow.NewID()
	e.started[key] = id.String()
	input, _ := body["input"].(map[string]any)
	e.inputs = append(e.inputs, input)
	schemaID, _ := body["schemaID"].(string)
	graph := e.graphs.byID[schemaID]
	// The real engine saves the workflow after the trigger has answered.
	go func() {
		time.Sleep(20 * time.Millisecond)
		e.run(id, graph, input)
	}()
	return map[string]any{"workflowId": id.String()}
}

func (e *engine) run(id pkgworkflow.ID, graph *workflow.Graph, input map[string]any) *workflow.Workflow {
	wf := workflow.New(id, graph, "default")
	wf.SetState(workflow.StateRunning)
	assert.NoError(e.t, e.journals.Append(id.String(), workflow.JournalEntry{
		Sequence: 1, Type: workflow.JournalStepStarted, FunctionNodeID: graph.Trigger().ID(), ExecID: "0", Input: input,
	}))
	if e.onStart != nil {
		e.onStart(wf)
	}
	assert.NoError(e.t, e.workflows.Create(wf))
	return wf
}

// ask makes the workflow wait on a node.
func (e *engine) ask(wf *workflow.Workflow, node string) {
	wf.SetState(workflow.StateSleeping)
	assert.NoError(e.t, e.journals.Append(wf.ID().String(), workflow.JournalEntry{
		Sequence: 2, Type: workflow.JournalStepStarted, FunctionNodeID: node, ExecID: "exec-" + node,
	}))
	assert.NoError(e.t, e.awakeables.Save(&workflow.Awakeable{
		ID: "awk-" + node, WorkflowID: wf.ID(), ExecID: pkgworkflow.ExecID("exec-" + node), Status: workflow.AwakeablePending,
	}))
}

func finish(wf *workflow.Workflow, outputs map[string]any) {
	wf.RestoreAggregatedOutput(outputs)
	wf.SetState(workflow.StateFinished)
}

func schema(id string, a2aConfig *workflow.A2AConfig) *workflow.GraphSchema {
	return &workflow.GraphSchema{
		ID: id, Name: "Quotes", A2A: a2aConfig,
		Nodes: []*workflow.NodeSchema{
			{ID: "start", Function: "fuse/pkg/debug/nil"},
			{ID: "ask", Function: "system/wait"},
			{ID: "answer", Function: "fuse/pkg/debug/nil"},
		},
		Edges: []*workflow.EdgeSchema{{ID: "e1", From: "start", To: "ask"}, {ID: "e2", From: "ask", To: "answer"}},
	}
}

func published() *workflow.A2AConfig {
	return &workflow.A2AConfig{Enabled: true, Description: "Gives quotes", Output: "answer.text"}
}

func (e *engine) serve(maxWait time.Duration) *httptest.Server {
	router := mux.NewRouter()
	e.register(router)
	var srv *httptest.Server
	a2aserver.Register(router, "/a2a/", a2aserver.Options{
		API: router, Graphs: e.graphs, Workflows: e.workflows, Journals: e.journals, Awakeables: e.awakeables,
		KeysRequired: true, MaxWait: maxWait,
		BaseURL: func(*http.Request) string { return srv.URL },
	})
	srv = httptest.NewServer(router)
	e.t.Cleanup(srv.Close)
	return srv
}

type bearer struct{}

func (bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer fuse_key")
	return http.DefaultTransport.RoundTrip(r)
}

// connect opens the library's client for protocol 1.0, or 0.3 when legacy is set.
func connect(t *testing.T, srv *httptest.Server, schemaID string, legacy bool) (*a2aclient.Client, *a2a.AgentCard) {
	t.Helper()
	httpClient := &http.Client{Transport: bearer{}}
	resolver := &agentcard.Resolver{Client: httpClient, CardParser: a2av0.NewAgentCardParser()}
	card, err := resolver.Resolve(context.Background(), srv.URL+"/a2a/"+schemaID+"/.well-known/agent-card.json")
	require.NoError(t, err)
	option := a2aclient.WithJSONRPCTransport(httpClient)
	if legacy {
		option = a2av0.WithJSONRPCTransport(a2av0.JSONRPCTransportConfig{Client: httpClient})
	}
	client, err := a2aclient.NewFactory(a2aclient.WithDefaultsDisabled(), option).CreateFromCard(context.Background(), card)
	require.NoError(t, err)
	return client, card
}

func say(text string) *a2a.SendMessageRequest {
	return &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))}
}

func send(t *testing.T, client *a2aclient.Client, req *a2a.SendMessageRequest) *a2a.Task {
	t.Helper()
	result, err := client.SendMessage(context.Background(), req)
	require.NoError(t, err)
	task, ok := result.(*a2a.Task)
	require.True(t, ok, "%T", result)
	return task
}

func TestCard(t *testing.T) {
	srv := newEngine(t, schema("quotes", published())).serve(time.Second)
	_, card := connect(t, srv, "quotes", false)

	assert.Equal(t, "Quotes", card.Name)
	assert.Equal(t, "Gives quotes", card.Description)
	assert.Equal(t, "3", card.Version)
	assert.False(t, card.Capabilities.Streaming)
	assert.False(t, card.Capabilities.PushNotifications)
	require.Len(t, card.SupportedInterfaces, 2)
	assert.Equal(t, srv.URL+"/a2a/quotes", card.SupportedInterfaces[0].URL)
	assert.Len(t, card.SecurityRequirements, 1)
}

func TestOnlyPublishedSchemasAreServed(t *testing.T) {
	srv := newEngine(t, schema("private", nil), schema("off", &workflow.A2AConfig{Description: "x"})).serve(time.Second)
	for _, id := range []string{"private", "off", "missing"} {
		for _, path := range []string{"/a2a/" + id, "/a2a/" + id + "/.well-known/agent-card.json"} {
			resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader("{}"))
			require.NoError(t, err)
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			assert.Equal(t, http.StatusNotFound, resp.StatusCode, path)
			assert.Equal(t, "agent not found\n", string(body))
		}
	}
}

func TestSendMessage_RunsTheWorkflow(t *testing.T) {
	for name, legacy := range map[string]bool{"protocol 1.0": false, "protocol 0.3": true} {
		t.Run(name, func(t *testing.T) {
			e := newEngine(t, schema("quotes", published()))
			e.onStart = func(wf *workflow.Workflow) {
				finish(wf, map[string]any{"start": map[string]any{"internal": "x"}, "answer": map[string]any{"text": "42", "tokens": 7}})
			}
			client, _ := connect(t, e.serve(5*time.Second), "quotes", legacy)
			req := say("How much?")
			req.Message.ContextID = "ctx-1"
			req.Message.Parts = append(req.Message.Parts, a2a.NewDataPart(map[string]any{"year": 2026}))

			task := send(t, client, req)

			assert.Equal(t, a2a.TaskStateCompleted, task.Status.State)
			assert.Equal(t, "ctx-1", task.ContextID)
			require.Len(t, task.Artifacts, 1)
			assert.Equal(t, "42", task.Artifacts[0].Parts[0].Text())
			require.Len(t, e.inputs, 1)
			assert.Equal(t, "How much?", e.inputs[0]["message"])
			assert.Equal(t, map[string]any{"year": 2026.0}, e.inputs[0]["data"])
			assert.Equal(t, "ctx-1", e.inputs[0]["contextId"])
			assert.Equal(t, []string{"Bearer fuse_key"}, e.authz)

			again := send(t, client, req)
			assert.Equal(t, task.ID, again.ID, "the same message must not run the workflow twice")
			assert.Len(t, e.inputs, 1)

			read, err := client.GetTask(context.Background(), &a2a.GetTaskRequest{ID: task.ID})
			require.NoError(t, err)
			assert.Equal(t, task.Artifacts, read.Artifacts)
		})
	}
}

func TestSendMessage_WithoutAnOutputPath(t *testing.T) {
	config := published()
	config.Output = ""
	e := newEngine(t, schema("quotes", config))
	e.onStart = func(wf *workflow.Workflow) {
		finish(wf, map[string]any{"start": map[string]any{"internal": "x"}, "answer": map[string]any{"total": 42.0}})
	}
	client, _ := connect(t, e.serve(5*time.Second), "quotes", false)
	task := send(t, client, say("go"))
	require.Len(t, task.Artifacts, 1, "only the last node's output")
	assert.Equal(t, map[string]any{"total": 42.0}, task.Artifacts[0].Parts[0].Data())
}

func TestSendMessage_ReturnsAWorkingTaskAfterTheWait(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(100*time.Millisecond), "quotes", false)

	task := send(t, client, say("go"))
	assert.Equal(t, a2a.TaskStateWorking, task.Status.State)
	assert.NotEmpty(t, task.ContextID, "a context is generated when the caller sends none")
	assert.Equal(t, task.ContextID, e.inputs[0]["contextId"])

	wf, err := e.workflows.Get(string(task.ID))
	require.NoError(t, err)
	wf.SetState(workflow.StateError)
	read, err := client.GetTask(context.Background(), &a2a.GetTaskRequest{ID: task.ID})
	require.NoError(t, err)
	assert.Equal(t, a2a.TaskStateFailed, read.Status.State)
	assert.Equal(t, "The workflow ended with an error.", read.Status.Message.Parts[0].Text())
}

func TestSendMessage_ReturnImmediately(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(time.Minute), "quotes", false)
	req := say("go")
	req.Config = &a2a.SendMessageConfig{ReturnImmediately: true}
	began := time.Now()
	task := send(t, client, req)
	assert.Less(t, time.Since(began), 5*time.Second)
	_, err := client.GetTask(context.Background(), &a2a.GetTaskRequest{ID: task.ID})
	assert.NoError(t, err, "the task must be readable as soon as its id is known")
}

func TestQuestion_IsAnsweredByTheNextMessage(t *testing.T) {
	config := published()
	config.Questions = []workflow.A2AQuestion{{Node: "ask", Prompt: "Which year?"}}
	e := newEngine(t, schema("quotes", config))
	var wf *workflow.Workflow
	e.onStart = func(started *workflow.Workflow) {
		wf = started
		e.ask(wf, "ask")
	}
	e.onResolve = func(data map[string]any) {
		finish(wf, map[string]any{"answer": map[string]any{"text": "in " + data["message"].(string)}})
	}
	client, _ := connect(t, e.serve(5*time.Second), "quotes", false)

	task := send(t, client, say("go"))
	require.Equal(t, a2a.TaskStateInputRequired, task.Status.State)
	assert.Equal(t, "Which year?", task.Status.Message.Parts[0].Text())

	wrong := say("2026")
	wrong.Message.TaskID, wrong.Message.ContextID = task.ID, "another"
	_, err := client.SendMessage(context.Background(), wrong)
	require.ErrorIs(t, err, a2a.ErrInvalidParams)

	reply := say("2026")
	reply.Message.TaskID, reply.Message.ContextID = task.ID, task.ContextID
	done := send(t, client, reply)
	assert.Equal(t, task.ID, done.ID)
	assert.Equal(t, a2a.TaskStateCompleted, done.Status.State)
	assert.Equal(t, "in 2026", done.Artifacts[0].Parts[0].Text())

	reply.Message.ID = "another-message"
	_, err = client.SendMessage(context.Background(), reply)
	assert.ErrorIs(t, err, a2a.ErrUnsupportedOperation, "a finished task takes no more messages")
}

func TestQuestion_OtherWaitsStayHidden(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	e.onStart = func(wf *workflow.Workflow) { e.ask(wf, "ask") }
	client, _ := connect(t, e.serve(100*time.Millisecond), "quotes", false)

	task := send(t, client, say("go"))
	assert.Equal(t, a2a.TaskStateWorking, task.Status.State)

	reply := say("approved")
	reply.Message.TaskID = task.ID
	_, err := client.SendMessage(context.Background(), reply)
	assert.ErrorIs(t, err, a2a.ErrUnsupportedOperation)
	pending, err := e.awakeables.FindPending(string(task.ID))
	require.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestCancelTask(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(0), "quotes", false)
	task := send(t, client, say("go"))

	canceled, err := client.CancelTask(context.Background(), &a2a.CancelTaskRequest{ID: task.ID})
	require.NoError(t, err)
	assert.Equal(t, a2a.TaskStateCanceled, canceled.Status.State)
	_, err = client.CancelTask(context.Background(), &a2a.CancelTaskRequest{ID: task.ID})
	assert.ErrorIs(t, err, a2a.ErrTaskNotCancelable)
}

func TestTasksOfOthersAreNotFound(t *testing.T) {
	e := newEngine(t, schema("quotes", published()), schema("other", published()))
	otherSchema := e.run(pkgworkflow.NewID(), e.graphs.byID["other"], map[string]any{"contextId": "c"})
	startedOverREST := e.run(pkgworkflow.NewID(), e.graphs.byID["quotes"], map[string]any{"customer": "x"})
	client, _ := connect(t, e.serve(0), "quotes", false)

	for _, id := range []string{otherSchema.ID().String(), startedOverREST.ID().String(), "missing"} {
		_, err := client.GetTask(context.Background(), &a2a.GetTaskRequest{ID: a2a.TaskID(id)})
		require.ErrorIs(t, err, a2a.ErrTaskNotFound)
		_, err = client.CancelTask(context.Background(), &a2a.CancelTaskRequest{ID: a2a.TaskID(id)})
		require.ErrorIs(t, err, a2a.ErrTaskNotFound)
	}
	assert.Empty(t, e.authz, "nothing may reach the API")
}

func TestSendMessage_Refusals(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(0), "quotes", false)
	withPart := func(part *a2a.Part) *a2a.SendMessageRequest {
		return &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, part)}
	}
	push := say("go")
	push.Config = &a2a.SendMessageConfig{PushConfig: &a2a.PushConfig{URL: "https://example.com"}}
	tests := []struct {
		name string
		req  *a2a.SendMessageRequest
		want error
	}{
		{"a file", withPart(a2a.NewRawPart([]byte("x"))), a2a.ErrUnsupportedContentType},
		{"data that is not an object", withPart(a2a.NewDataPart([]any{1})), a2a.ErrUnsupportedContentType},
		{"push notifications", push, a2a.ErrPushNotificationNotSupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := client.SendMessage(context.Background(), tt.req)
			assert.ErrorIs(t, err, tt.want)
		})
	}
	assert.Empty(t, e.inputs)
}

func TestSendMessage_ErrorsOfTheAPI(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(0), "quotes", false)
	for status, want := range map[int]error{
		http.StatusForbidden:           a2a.ErrUnauthorized,
		http.StatusInternalServerError: a2a.ErrInternalError,
	} {
		e.status = status
		_, err := client.SendMessage(context.Background(), say("go"))
		require.ErrorIs(t, err, want)
		assert.NotContains(t, err.Error(), "secret detail")
	}
}

func TestStreamingIsNotOffered(t *testing.T) {
	e := newEngine(t, schema("quotes", published()))
	client, _ := connect(t, e.serve(0), "quotes", false)
	_, err := client.ListTasks(context.Background(), &a2a.ListTasksRequest{})
	assert.ErrorIs(t, err, a2a.ErrUnsupportedOperation)

	body := `{"jsonrpc":"2.0","id":"1","method":"SendStreamingMessage","params":{"message":{"messageId":"m","role":"ROLE_USER","parts":[{"text":"x"}]}}}`
	req, err := http.NewRequest(http.MethodPost, e.serve(0).URL+"/a2a/quotes", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("A2A-Version", "1.0")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "not supported")
	assert.Empty(t, e.inputs)
}
