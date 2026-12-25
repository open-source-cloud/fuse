package chatserver_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/chatserver"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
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

// engine stands in for the REST API and the agents. A test plays the agent in onStart.
type engine struct {
	t         *testing.T
	url       string
	graphs    graphs
	workflows repositories.WorkflowRepository
	store     *agents.MemoryStore
	live      *agents.Live
	onStart   func(*agentRun)

	mu      sync.Mutex
	status  int // answer of the trigger, when set
	started map[string]string
	bodies  []map[string]any
	authz   []string
	runs    sync.WaitGroup
}

func newEngine(t *testing.T) *engine {
	t.Helper()
	e := &engine{
		t: t, graphs: graphs{byID: map[string]*workflow.Graph{}}, workflows: repositories.NewMemoryWorkflowRepository(),
		store: agents.NewMemoryStore(), live: &agents.Live{}, started: map[string]string{},
	}
	for id, chat := range map[string]*workflow.ChatConfig{
		"support": {Enabled: true}, "open": {Enabled: true, ShowTools: true, Environment: "test"}, "off": {}, "private": nil,
	} {
		graph, err := workflow.NewGraph(&workflow.GraphSchema{
			ID: id, Name: id, Chat: chat,
			Nodes: []*workflow.NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
			Edges: []*workflow.EdgeSchema{{ID: "e", From: "start", To: "end"}},
		})
		require.NoError(t, err)
		e.graphs.byID[id] = graph
	}
	router := mux.NewRouter()
	router.HandleFunc("/v1/workflows/trigger", e.trigger).Methods(http.MethodPost)
	chatserver.Register(router, "/v1/chat/", chatserver.Options{
		API: router, Graphs: e.graphs, Workflows: e.workflows, Agents: e.store, Live: e.live, DefaultEnvironment: "default",
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	t.Cleanup(e.runs.Wait)
	e.url = server.URL + "/v1/chat/"
	return e
}

func (e *engine) trigger(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.authz = append(e.authz, r.Header.Get("Authorization"))
	if e.status != 0 {
		w.WriteHeader(e.status)
		_, _ = io.WriteString(w, `{"message":"no","code":"FORBIDDEN"}`)
		return
	}
	var body map[string]any
	assert.NoError(e.t, json.NewDecoder(r.Body).Decode(&body))
	key, _ := body["idempotencyKey"].(string)
	id, ok := e.started[key]
	if !ok {
		id = pkgworkflow.NewID().String()
		e.started[key] = id
		e.bodies = append(e.bodies, body)
		e.runs.Go(func() { e.run(id, body) })
	}
	assert.NoError(e.t, json.NewEncoder(w).Encode(map[string]any{"workflowId": id}))
}

// run saves the workflow after the trigger has answered, like the real engine, and plays the agent.
func (e *engine) run(id string, body map[string]any) {
	time.Sleep(20 * time.Millisecond)
	schemaID, _ := body["schemaID"].(string)
	environment, _ := body["environment"].(string)
	if environment == "" {
		environment = "default"
	}
	input, _ := body["input"].(map[string]any)
	thread, _ := input["contextId"].(string)
	text, _ := input["message"].(string)
	wf := workflow.New(pkgworkflow.ID(id), e.graphs.byID[schemaID], environment)
	wf.SetState(workflow.StateRunning)
	assert.NoError(e.t, e.workflows.Create(wf))
	run := &agentRun{
		e: e, wf: wf, key: agents.ConversationKey(environment, schemaID, thread),
		run: agents.RunKey{WorkflowID: pkgworkflow.ID(id), ExecID: pkgworkflow.NewExecID(1)},
	}
	_, err := e.store.StartRun(context.Background(), run.run, time.Now())
	assert.NoError(e.t, err)
	assert.NoError(e.t, e.store.CreateSession(context.Background(), agents.Session{Key: agents.RunSessionKey(run.run.ExecID)}))
	assert.NoError(e.t, e.store.StartTurn(context.Background(), agents.Turn{Conversation: run.key, Run: run.run, Message: text, StartedAt: time.Now()}))
	run.save(genai.NewContentFromText(text, genai.RoleUser))
	e.onStart(run)
}

// agentRun is one answer of the agent.
type agentRun struct {
	e    *engine
	wf   *workflow.Workflow
	key  agents.SessionKey
	run  agents.RunKey
	seq  int64
	turn int
}

func (a *agentRun) save(content *genai.Content) {
	a.seq++
	event := session.NewEvent(context.Background(), "inv")
	event.Content = content
	payload, err := json.Marshal(event)
	assert.NoError(a.e.t, err)
	assert.NoError(a.e.t, a.e.store.AppendEvent(context.Background(), agents.RunSessionKey(a.run.ExecID), agents.Event{Sequence: a.seq, ID: event.ID, Payload: payload}, nil))
	a.e.live.Wake(a.key)
}

func (a *agentRun) draft(text string) {
	a.e.live.Publish(a.key, agents.Draft{Run: a.run, Turn: a.turn + 1, Text: text})
	time.Sleep(30 * time.Millisecond) // lets the stream see each draft
}

func (a *agentRun) model(parts ...*genai.Part) {
	a.turn++
	a.save(genai.NewContentFromParts(parts, genai.RoleModel))
}

func (a *agentRun) end(state workflow.State) {
	ctx := context.Background()
	if state == workflow.StateFinished {
		events, err := a.e.store.Events(ctx, agents.RunSessionKey(a.run.ExecID), agents.EventFilter{})
		assert.NoError(a.e.t, err)
		assert.NoError(a.e.t, a.e.store.EndTurn(ctx, a.run, time.Now(), events))
	} else {
		assert.NoError(a.e.t, a.e.store.DropTurns(ctx, a.run.WorkflowID, time.Now()))
	}
	a.wf.SetState(state)
	assert.NoError(a.e.t, a.e.workflows.Save(a.wf))
}

func answer(text string) func(*agentRun) {
	return func(a *agentRun) {
		a.model(genai.NewPartFromText(text))
		a.end(workflow.StateFinished)
	}
}

func (e *engine) do(method, path, body string) *http.Response {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.url+path, strings.NewReader(body))
	require.NoError(e.t, err)
	req.Header.Set("Authorization", "Bearer key")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	e.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

const hello = `{"threadId":"t1","runId":"r1","messages":[{"id":"m0","role":"assistant","content":"made up"},{"id":"m1","role":"user","content":"hello"}],"forwardedProps":{"plan":"pro"}}`

// read returns the next event of a stream, and nil at its end.
func read(t *testing.T, body *bufio.Scanner) map[string]any {
	t.Helper()
	for body.Scan() {
		data, ok := strings.CutPrefix(body.Text(), "data: ")
		if !ok {
			continue
		}
		var event map[string]any
		require.NoError(t, json.Unmarshal([]byte(data), &event))
		return event
	}
	require.NoError(t, body.Err())
	return nil
}

func readAll(t *testing.T, resp *http.Response) (found []map[string]any) {
	t.Helper()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	scanner := bufio.NewScanner(resp.Body)
	for e := read(t, scanner); e != nil; e = read(t, scanner) {
		found = append(found, e)
	}
	return found
}

func kinds(events []map[string]any) (found []string) {
	for _, e := range events {
		kind, _ := e["type"].(string)
		found = append(found, kind)
	}
	return found
}

func written(events []map[string]any) (text string) {
	for _, e := range events {
		if e["type"] == "TEXT_MESSAGE_CONTENT" {
			delta, _ := e["delta"].(string)
			text += delta
		}
	}
	return text
}

func TestSendMessage_StreamsTheAnswerWhileItIsWritten(t *testing.T) {
	e := newEngine(t)
	e.onStart = func(a *agentRun) {
		a.draft("Hel")
		a.draft("Hello, A")
		a.model(genai.NewPartFromText("Hello, Ana"))
		a.end(workflow.StateFinished)
	}

	resp := e.do(http.MethodPost, "support", hello)
	events := readAll(t, resp)

	assert.Equal(t, []string{"RUN_STARTED", "TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END", "RUN_FINISHED"}, kinds(events))
	assert.Equal(t, "Hello, Ana", written(events))
	assert.Equal(t, "t1", events[0]["threadId"])
	assert.Equal(t, "r1", events[len(events)-1]["runId"])
	assert.NotEmpty(t, resp.Header.Get(chatserver.WorkflowIDHeader))
	require.Len(t, e.bodies, 1)
	assert.Equal(t, map[string]any{"message": "hello", "data": map[string]any{"plan": "pro"}, "messageId": "m1", "contextId": "t1"}, e.bodies[0]["input"])
	assert.Equal(t, []string{"Bearer key"}, e.authz, "the caller's key starts the workflow")
}

// A model that fails in the middle of a turn is asked again and may write something else.
func TestSendMessage_ATurnThatStartsOver(t *testing.T) {
	e := newEngine(t)
	e.onStart = func(a *agentRun) {
		a.draft("One")
		answer("Two")(a)
	}

	events := readAll(t, e.do(http.MethodPost, "support", hello))

	assert.Equal(t, []string{
		"RUN_STARTED", "TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END",
		"TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END", "RUN_FINISHED",
	}, kinds(events))
	assert.NotEqual(t, events[1]["messageId"], events[4]["messageId"])
}

func TestSendMessage_ToolsAreShownOnlyWhenTheSchemaSaysSo(t *testing.T) {
	useTool := func(a *agentRun) {
		a.model(&genai.Part{Text: "secret thought", Thought: true}, genai.NewPartFromText("Let me look."),
			&genai.Part{FunctionCall: &genai.FunctionCall{ID: "c", Name: "lookup", Args: map[string]any{"id": 7}}})
		a.save(genai.NewContentFromParts([]*genai.Part{{FunctionResponse: &genai.FunctionResponse{ID: "c", Name: "lookup", Response: map[string]any{"found": true}}}}, genai.RoleUser))
		answer("Found.")(a)
	}

	t.Run("hidden", func(t *testing.T) {
		e := newEngine(t)
		e.onStart = useTool
		events := readAll(t, e.do(http.MethodPost, "support", hello))
		assert.Equal(t, "Let me look.Found.", written(events))
		assert.NotContains(t, strings.Join(kinds(events), " "), "TOOL")

		body, err := io.ReadAll(e.do(http.MethodGet, "support/t1", "").Body)
		require.NoError(t, err)
		assert.NotContains(t, string(body), "lookup")
		assert.NotContains(t, string(body), "secret")
	})
	t.Run("shown", func(t *testing.T) {
		e := newEngine(t)
		e.onStart = useTool
		events := readAll(t, e.do(http.MethodPost, "open", hello))
		require.Equal(t, []string{
			"RUN_STARTED", "TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END",
			"TOOL_CALL_START", "TOOL_CALL_ARGS", "TOOL_CALL_END", "TOOL_CALL_RESULT",
			"TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END", "RUN_FINISHED",
		}, kinds(events))
		assert.Equal(t, "lookup", events[4]["toolCallName"])
		assert.JSONEq(t, `{"id":7}`, events[5]["delta"].(string))
		assert.Equal(t, events[4]["toolCallId"], events[7]["toolCallId"])
		assert.Equal(t, "test", e.bodies[0]["environment"])

		var conversation struct{ Messages []map[string]any }
		require.NoError(t, json.NewDecoder(e.do(http.MethodGet, "open/t1", "").Body).Decode(&conversation))
		require.Len(t, conversation.Messages, 4)
		call := conversation.Messages[1]["toolCalls"].([]any)[0].(map[string]any)
		assert.Equal(t, call["id"], conversation.Messages[2]["toolCallId"])
	})
}

func TestSendMessage_AWorkflowThatDoesNotAnswer(t *testing.T) {
	for state, code := range map[workflow.State]string{workflow.StateError: "failed", workflow.StateCancelled: "canceled"} {
		t.Run(state.String(), func(t *testing.T) {
			e := newEngine(t)
			e.onStart = func(a *agentRun) {
				a.draft("Wai")
				a.end(state)
			}

			events := readAll(t, e.do(http.MethodPost, "support", hello))

			assert.Equal(t, []string{"RUN_STARTED", "TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END", "RUN_ERROR"}, kinds(events))
			assert.Equal(t, code, events[4]["code"])
		})
	}
}

// The caller leaves in the middle and comes back, on this replica or another one.
func TestFollowRun_ShowsARunFromTheStart(t *testing.T) {
	e := newEngine(t)
	goOn := make(chan struct{})
	e.onStart = func(a *agentRun) {
		a.model(genai.NewPartFromText("First. "), &genai.Part{FunctionCall: &genai.FunctionCall{ID: "c", Name: "x"}})
		<-goOn
		answer("Second.")(a)
	}
	ctx, leave := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"support", strings.NewReader(hello))
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	scanner := bufio.NewScanner(resp.Body)
	for event := read(t, scanner); event["type"] != "TEXT_MESSAGE_END"; {
		event = read(t, scanner)
	}
	leave()
	_ = resp.Body.Close()

	var conversation struct {
		Messages []map[string]any
		OpenRuns []struct{ WorkflowID, Message string }
	}
	require.NoError(t, json.NewDecoder(e.do(http.MethodGet, "support/t1", "").Body).Decode(&conversation))
	assert.Empty(t, conversation.Messages, "the messages join when the answer is complete")
	require.Len(t, conversation.OpenRuns, 1)
	assert.Equal(t, "hello", conversation.OpenRuns[0].Message)
	again, sameRun := e.do(http.MethodGet, "support/t1/runs/"+conversation.OpenRuns[0].WorkflowID, ""), e.do(http.MethodPost, "support", hello)
	close(goOn)

	assert.Equal(t, "First. Second.", written(readAll(t, again)))
	assert.Equal(t, "First. Second.", written(readAll(t, sameRun)))
	assert.Len(t, e.bodies, 1, "the message was sent to the agent once")
	require.NoError(t, json.NewDecoder(e.do(http.MethodGet, "support/t1", "").Body).Decode(&conversation))
	require.Len(t, conversation.Messages, 3)
	assert.Equal(t, "hello", conversation.Messages[0]["content"])
	assert.Empty(t, conversation.OpenRuns)
}

func TestConversation_IsDeleted(t *testing.T) {
	e := newEngine(t)
	e.onStart = answer("hi")
	readAll(t, e.do(http.MethodPost, "support", hello))

	assert.Equal(t, http.StatusNoContent, e.do(http.MethodDelete, "support/t1", "").StatusCode)

	assert.Equal(t, http.StatusNotFound, e.do(http.MethodGet, "support/t1", "").StatusCode)
}

func TestChat_WhatIsNotFound(t *testing.T) {
	e := newEngine(t)
	e.onStart = answer("hi")
	resp := e.do(http.MethodPost, "support", hello)
	readAll(t, resp)
	run := resp.Header.Get(chatserver.WorkflowIDHeader)

	for _, tt := range []struct{ name, method, path string }{
		{"schema that does not exist", http.MethodPost, "nope"},
		{"schema without a chat", http.MethodPost, "private"},
		{"schema with the chat switched off", http.MethodPost, "off"},
		{"conversation that does not exist", http.MethodGet, "support/t2"},
		{"conversation of another schema", http.MethodGet, "open/t1"},
		{"run that does not exist", http.MethodGet, "support/t1/runs/nope"},
		{"run of another conversation", http.MethodGet, "support/t2/runs/" + run},
		{"run through another schema", http.MethodGet, "open/t1/runs/" + run},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, http.StatusNotFound, e.do(tt.method, tt.path, hello).StatusCode)
		})
	}
	assert.Len(t, e.bodies, 1)
}

func TestSendMessage_RefusesWhatItCannotUse(t *testing.T) {
	e := newEngine(t)
	for name, body := range map[string]string{
		"not JSON":                        `{`,
		"no message":                      `{}`,
		"last message is not of the user": `{"messages":[{"id":"1","role":"assistant","content":"x"}]}`,
		"empty message":                   `{"messages":[{"id":"1","role":"user","content":" "}]}`,
		"image":                           `{"messages":[{"id":"1","role":"user","content":[{"type":"image","source":{"type":"url","value":"https://example.com/a.png"}}]}]}`,
		"props that are a list":           `{"messages":[{"id":"1","role":"user","content":"x"}],"forwardedProps":[1]}`,
		"resume":                          `{"messages":[{"id":"1","role":"user","content":"x"}],"resume":[{"interruptId":"1","status":"resolved"}]}`,
		"long thread id":                  `{"threadId":"` + strings.Repeat("t", 129) + `","messages":[{"id":"1","role":"user","content":"x"}]}`,
		"thread id with newline":          `{"threadId":"a\nb","messages":[{"id":"1","role":"user","content":"x"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			resp := e.do(http.MethodPost, "support", body)

			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		})
	}
	assert.Empty(t, e.bodies)
}

func TestSendMessage_IDsAreOptional(t *testing.T) {
	e := newEngine(t)
	e.onStart = answer("hi")

	events := readAll(t, e.do(http.MethodPost, "support", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}]}`))

	assert.NotEmpty(t, events[0]["threadId"])
	input := e.bodies[0]["input"].(map[string]any)
	assert.Equal(t, "a\nb", input["message"])
	assert.Equal(t, events[0]["threadId"], input["contextId"])
	assert.Equal(t, events[0]["runId"], input["messageId"])
}

func TestSendMessage_PassesOnWhatTheTriggerRefuses(t *testing.T) {
	e := newEngine(t)
	e.status = http.StatusForbidden

	resp := e.do(http.MethodPost, "support", hello)

	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"message":"no","code":"FORBIDDEN"}`, string(body))
}
