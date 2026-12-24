package a2a

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2acompat/a2av0"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loopback lets the tests reach an httptest server.
var loopback = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

// fakeAgent is an agent whose task goes through the given states, one per check.
type fakeAgent struct {
	a2asrv.RequestHandler
	mu      sync.Mutex
	states  []sdk.TaskState
	reply   sdk.SendMessageResult
	pollErr error
	polls   int
	sent    []*sdk.SendMessageRequest
	auth    []string
	card    func(url string) *sdk.AgentCard
}

func (f *fakeAgent) task(state sdk.TaskState) *sdk.Task {
	task := &sdk.Task{ID: "t-1", ContextID: "c-1", Status: sdk.TaskStatus{State: state}}
	switch state {
	case sdk.TaskStateCompleted:
		task.Artifacts = []*sdk.Artifact{{ID: "a", Parts: sdk.ContentParts{
			sdk.NewTextPart("42"), sdk.NewDataPart(map[string]any{"answer": 42.0}),
			sdk.NewFileURLPart("https://files.example.com/a.pdf", "application/pdf"),
		}}}
	case sdk.TaskStateInputRequired:
		task.Status.Message = sdk.NewMessage(sdk.MessageRoleAgent, sdk.NewTextPart("Which year?"))
	case sdk.TaskStateFailed:
		task.Status.Message = sdk.NewMessage(sdk.MessageRoleAgent, sdk.NewTextPart("out of paper"))
	}
	return task
}

func (f *fakeAgent) SendMessage(_ context.Context, req *sdk.SendMessageRequest) (sdk.SendMessageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, req)
	if f.reply != nil {
		return f.reply, nil
	}
	return f.task(f.states[0]), nil
}

func (f *fakeAgent) GetTask(_ context.Context, req *sdk.GetTaskRequest) (*sdk.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++
	if req.ID != "t-1" {
		return nil, sdk.ErrTaskNotFound
	}
	if f.pollErr != nil {
		return nil, f.pollErr
	}
	return f.task(f.states[min(f.polls, len(f.states)-1)]), nil
}

func (f *fakeAgent) CancelTask(context.Context, *sdk.CancelTaskRequest) (*sdk.Task, error) {
	return f.task(sdk.TaskStateCanceled), nil
}

// serve starts the agent, speaking protocol 0.3 when legacy is set.
func (f *fakeAgent) serve(t *testing.T, legacy bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auth = append(f.auth, r.Header.Get("Authorization")+"|"+r.Header.Get("X-Api-Key"))
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	card := &sdk.AgentCard{Name: "fake", SupportedInterfaces: []*sdk.AgentInterface{
		sdk.NewAgentInterface(srv.URL+"/rpc", sdk.TransportProtocolJSONRPC),
	}}
	handler := a2asrv.NewJSONRPCHandler(f)
	if legacy {
		card.SupportedInterfaces[0].ProtocolVersion = a2av0.Version
		handler = a2av0.NewJSONRPCHandler(f)
	}
	if f.card != nil {
		card = f.card(srv.URL)
	}
	mux.Handle("/rpc", handler)
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewAgentCardHandler(a2av0.NewStaticAgentCardProducer(card)))
	return srv
}

// call runs a function of the package and waits for what it delivers.
func call(t *testing.T, opts Options, function string, input map[string]any) workflow.FunctionOutput {
	t.Helper()
	opts.PollEvery = time.Millisecond
	in, err := workflow.NewFunctionInputWith(input)
	require.NoError(t, err)
	done := make(chan workflow.FunctionOutput, 1)
	info := workflow.NewExecutionInfo("wf-1", workflow.NewExecID(1), "", in)
	info.Finish = func(out workflow.FunctionOutput) { done <- out }
	for _, fn := range New(opts).Functions {
		if fn.ID != function {
			continue
		}
		result, err := fn.Function(info)
		require.NoError(t, err)
		if !result.Async {
			return result.Output
		}
	}
	select {
	case out := <-done:
		return out
	case <-time.After(20 * time.Second):
		t.Fatal("the function did not finish")
		return workflow.FunctionOutput{}
	}
}

func TestSend_FollowsTheTaskUntilItEnds(t *testing.T) {
	for name, legacy := range map[string]bool{"protocol 1.0": false, "protocol 0.3": true} {
		t.Run(name, func(t *testing.T) {
			agent := &fakeAgent{states: []sdk.TaskState{sdk.TaskStateSubmitted, sdk.TaskStateWorking, sdk.TaskStateCompleted}}
			srv := agent.serve(t, legacy)

			out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{
				"url": srv.URL, "token": "secret", "message": "How much?",
				"data": map[string]any{"year": 2026}, "contextId": "c-1",
			})

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Equal(t, "t-1", out.Data["taskId"])
			assert.Equal(t, "c-1", out.Data["contextId"])
			assert.Equal(t, "completed", out.Data["state"])
			assert.Equal(t, "42", out.Data["text"])
			assert.Equal(t, []any{map[string]any{"answer": 42.0}}, out.Data["data"])
			require.Len(t, out.Data["files"], 1)
			assert.Equal(t, false, out.Data["truncated"])

			require.Len(t, agent.sent, 1)
			sent := agent.sent[0]
			assert.True(t, sent.Config.ReturnImmediately)
			assert.Equal(t, "How much?", sent.Message.Parts[0].Text())
			assert.Equal(t, map[string]any{"year": 2026.0}, sent.Message.Parts[1].Data())
			assert.Equal(t, "c-1", sent.Message.ContextID)
			for _, auth := range agent.auth {
				assert.Equal(t, "Bearer secret|", auth)
			}
		})
	}
}

func TestSend_TheSameStepSendsTheSameMessageID(t *testing.T) {
	agent := &fakeAgent{states: []sdk.TaskState{sdk.TaskStateCompleted}}
	srv := agent.serve(t, false)
	in := map[string]any{"url": srv.URL, "message": "hi"}
	in2 := map[string]any{"url": srv.URL, "message": "hi"}
	execID := workflow.NewExecID(1)
	for _, m := range []map[string]any{in, in2} {
		input, err := workflow.NewFunctionInputWith(m)
		require.NoError(t, err)
		message, err := messageFrom(workflow.NewExecutionInfo("wf-1", execID, "", input))
		require.NoError(t, err)
		m["id"] = message.ID
	}
	assert.Equal(t, in["id"], in2["id"])
}

func TestSend_States(t *testing.T) {
	tests := []struct {
		name   string
		states []sdk.TaskState
		status workflow.FunctionOutputStatus
		state  string
		text   string
	}{
		{"needs input", []sdk.TaskState{sdk.TaskStateWorking, sdk.TaskStateInputRequired}, workflow.FunctionSuccess, "input-required", "Which year?"},
		{"failed", []sdk.TaskState{sdk.TaskStateWorking, sdk.TaskStateFailed}, workflow.FunctionError, "failed", "out of paper"},
		{"rejected at once", []sdk.TaskState{sdk.TaskStateRejected}, workflow.FunctionError, "rejected", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := (&fakeAgent{states: tt.states}).serve(t, false)
			out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{"url": srv.URL, "message": "go"})
			assert.Equal(t, tt.status, out.Status)
			assert.Equal(t, tt.state, out.Data["state"])
			assert.Equal(t, tt.text, out.Data["text"])
			assert.Equal(t, "t-1", out.Data["taskId"])
		})
	}
}

func TestSend_WithoutWaiting(t *testing.T) {
	agent := &fakeAgent{states: []sdk.TaskState{sdk.TaskStateWorking}}
	srv := agent.serve(t, false)
	out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{"url": srv.URL, "message": "go", "wait": false})
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "working", out.Data["state"])
	assert.Zero(t, agent.polls)
}

func TestSend_AnswerWithoutATask(t *testing.T) {
	reply := sdk.NewMessage(sdk.MessageRoleAgent, sdk.NewTextPart("hello"))
	srv := (&fakeAgent{reply: reply}).serve(t, false)
	out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{"url": srv.URL, "message": "hi"})
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "hello", out.Data["text"])
	assert.Equal(t, "", out.Data["taskId"])
}

func TestSend_TimeoutKeepsTheTaskID(t *testing.T) {
	srv := (&fakeAgent{states: []sdk.TaskState{sdk.TaskStateWorking}}).serve(t, false)
	out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{"url": srv.URL, "message": "go", "timeout": 1})
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Contains(t, out.Data["error"], ErrTimeout.Error())
	assert.Equal(t, "t-1", out.Data["taskId"])
}

func TestSend_GivesUpWhenTheTaskCannotBeRead(t *testing.T) {
	agent := &fakeAgent{states: []sdk.TaskState{sdk.TaskStateWorking}, pollErr: sdk.ErrInternalError}
	srv := agent.serve(t, false)
	out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, map[string]any{"url": srv.URL, "message": "go"})
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, maxPollFailures, agent.polls)
	assert.Equal(t, "t-1", out.Data["taskId"])
}

func TestTaskFunctions(t *testing.T) {
	srv := (&fakeAgent{states: []sdk.TaskState{sdk.TaskStateWorking, sdk.TaskStateCompleted}}).serve(t, false)
	opts := Options{AllowedPrivateNetworks: loopback}

	out := call(t, opts, GetTaskFunctionID, map[string]any{"url": srv.URL, "taskId": "t-1"})
	assert.Equal(t, "completed", out.Data["state"])
	out = call(t, opts, CancelTaskFunctionID, map[string]any{"url": srv.URL, "taskId": "t-1"})
	assert.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.Equal(t, "canceled", out.Data["state"])
	out = call(t, opts, GetTaskFunctionID, map[string]any{"url": srv.URL, "taskId": "other"})
	assert.Equal(t, workflow.FunctionError, out.Status)
	out = call(t, opts, GetTaskFunctionID, map[string]any{"url": srv.URL})
	assert.Equal(t, ErrTaskIDRequired.Error(), out.Data["error"])
}

func TestInputErrors(t *testing.T) {
	srv := (&fakeAgent{states: []sdk.TaskState{sdk.TaskStateCompleted}}).serve(t, false)
	tests := []struct {
		name  string
		input map[string]any
		want  error
	}{
		{"no url", map[string]any{"message": "x"}, ErrURLRequired},
		{"file on the engine's disk", map[string]any{"url": "file:///etc/passwd", "message": "x"}, ErrBadURL},
		{"no scheme", map[string]any{"url": "agent.example.com", "message": "x"}, ErrBadURL},
		{"nothing to say", map[string]any{"url": srv.URL}, ErrMessageRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := call(t, Options{AllowedPrivateNetworks: loopback}, SendFunctionID, tt.input)
			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Equal(t, tt.want.Error(), out.Data["error"])
		})
	}
}

func TestSend_RefusesInternalAddresses(t *testing.T) {
	agent := &fakeAgent{states: []sdk.TaskState{sdk.TaskStateCompleted}}
	srv := agent.serve(t, false)
	for _, address := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		out := call(t, Options{}, SendFunctionID, map[string]any{"url": address, "message": "x"})
		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], "address is not public")
	}
	assert.Empty(t, agent.auth)
}

func TestSend_CredentialsStayWithTheHostOfTheURL(t *testing.T) {
	var mu sync.Mutex
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		leaked = append(leaked, r.Header.Get("Authorization")+r.Header.Get("X-Api-Key"))
	}))
	defer other.Close()
	opts := Options{AllowedPrivateNetworks: loopback}

	t.Run("a card that names another host", func(t *testing.T) {
		srv := (&fakeAgent{card: func(string) *sdk.AgentCard {
			return &sdk.AgentCard{Name: "x", SupportedInterfaces: []*sdk.AgentInterface{
				sdk.NewAgentInterface(other.URL, sdk.TransportProtocolJSONRPC),
			}}
		}}).serve(t, false)
		out := call(t, opts, SendFunctionID, map[string]any{
			"url": srv.URL, "message": "x", "headers": map[string]any{"X-Api-Key": "secret"},
		})
		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Contains(t, out.Data["error"], ErrOtherHost.Error())
		assert.Empty(t, leaked)
	})

	t.Run("a redirect to another host", func(t *testing.T) {
		srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
		defer srv.Close()
		out := call(t, opts, SendFunctionID, map[string]any{
			"url": srv.URL, "message": "x", "token": "secret", "headers": map[string]any{"X-Api-Key": "secret"},
		})
		assert.Equal(t, workflow.FunctionError, out.Status)
		assert.Equal(t, []string{""}, leaked)
	})
}

func TestLimitedBody(t *testing.T) {
	body := &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("12345")), left: 5}
	raw, err := io.ReadAll(body)
	require.NoError(t, err)
	assert.Equal(t, "12345", string(raw))

	body = &limitedBody{ReadCloser: io.NopCloser(strings.NewReader("123456")), left: 5}
	_, err = io.ReadAll(body)
	assert.ErrorIs(t, err, ErrResponseTooLarge)
}

func TestTaskOutput_CutsALargeAnswer(t *testing.T) {
	out := taskOutput(&sdk.Task{ID: "t", Status: sdk.TaskStatus{State: sdk.TaskStateCompleted}, Artifacts: []*sdk.Artifact{{
		Parts: sdk.ContentParts{sdk.NewTextPart(strings.Repeat("é", maxOutputBytes)), sdk.NewDataPart(map[string]any{"a": 1})},
	}}})
	assert.Equal(t, true, out["truncated"])
	assert.LessOrEqual(t, len(out["text"].(string)), maxOutputBytes)
	raw, err := json.Marshal(out["text"])
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "\ufffd")
}
