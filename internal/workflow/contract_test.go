package workflow

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func contractSchema(t *testing.T, extra string) *GraphSchema {
	t.Helper()
	text := `{"id":"s","name":"s",
		"nodes":[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"a","function":"fuse/pkg/debug/nil"},
			{"id":"b","function":"fuse/pkg/debug/nil"},{"id":"answer","function":"system/respond"}],
		"edges":[{"id":"1","from":"start","to":"a"},{"id":"2","from":"start","to":"b"},{"id":"3","from":"a","to":"answer"}]` + extra + `}`
	var schema GraphSchema
	require.NoError(t, json.Unmarshal([]byte(text), &schema))
	return &schema
}

func TestGraphSchema_CheckContract(t *testing.T) {
	webhook := func(block string) string {
		return `,"triggerConfig":{"type":"webhook","webhook":{"path":"/x",` + block + `}}`
	}
	const object = `{"schema":{"type":"object"}}`
	tests := []struct {
		name, extra, wantErr string
	}{
		{name: "nothing declared"},
		{name: "typed input and output", extra: `,"input":` + object + `,"output":{"value":"a.x","model":"order"}`},
		{name: "output with only a value", extra: `,"output":{"value":"a"}`},
		{name: "model and schema", extra: `,"input":{"model":"m","schema":{}}`, wantErr: "input needs either"},
		{name: "empty input", extra: `,"input":{}`, wantErr: "input needs either"},
		{name: "empty output", extra: `,"output":{}`, wantErr: "output needs a value"},
		{name: "output of an unknown node", extra: `,"output":{"value":"nope.x"}`, wantErr: `node "nope"`},
		{name: "legacy webhook with any method", extra: webhook(`"method":"ANY"`)},
		{name: "api with a method that is not served", extra: webhook(`"method":"ANY","reply":{}`), wantErr: "is not one of GET"},
		{name: "GET with an input", extra: `,"input":` + object + webhook(`"method":"GET"`), wantErr: "has no body"},
		{name: "GET with a challenge", extra: webhook(`"method":"GET","reply":{},"challenge":{"verifyToken":"t"}`), wantErr: "already answers GET"},
		{name: "bearer with a secret", extra: webhook(`"auth":{"type":"bearer","token":"{{secret:hook}}"}`)},
		{name: "bearer with the token in the schema", extra: webhook(`"auth":{"type":"bearer","token":"abc"}`), wantErr: "auth.token must be"},
		{name: "signature without a secret", extra: webhook(`"auth":{"type":"signature"}`), wantErr: "needs the webhook's secret"},
		{name: "signature of Google without a secret", extra: webhook(`"auth":{"type":"signature"},"verify":{"type":"google","audience":"a","serviceAccount":"b"}`)},
		{name: "api key and a Google token", extra: webhook(`"auth":{"type":"apiKey"},"verify":{"type":"google","audience":"a","serviceAccount":"b"}`), wantErr: "has auth type signature"},
		{name: "typed messages of Pub/Sub", extra: `,"input":` + object + webhook(`"format":"pubsub"`)},
		{name: "Pub/Sub does not wait for a result", extra: webhook(`"format":"pubsub","reply":{}`), wantErr: "no request or reply"},
		{name: "open with a secret", extra: webhook(`"auth":{"type":"none"},"secret":"x"`), wantErr: "cannot have a secret"},
		{name: "api key with a token", extra: webhook(`"auth":{"type":"apiKey","token":"x"}`), wantErr: "only for auth type bearer"},
		{name: "unknown auth", extra: webhook(`"auth":{"type":"basic"}`), wantErr: `"basic" is not one of`},
		{name: "sensitive header", extra: webhook(`"request":{"headers":{"names":["Authorization"]}}`), wantErr: "may carry a credential"},
		{name: "bad header name", extra: webhook(`"request":{"headers":{"names":["a b"]}}`), wantErr: "is not a header name"},
		{name: "empty query", extra: webhook(`"request":{"query":{}}`), wantErr: "request.query needs either"},
		{name: "fixed response and reply", extra: webhook(`"reply":{},"response":{"body":"ok"}`), wantErr: "either a fixed response"},
		{name: "reply header of the server", extra: webhook(`"reply":{"headers":{"content-length":"1"}}`), wantErr: "cannot be set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := contractSchema(t, tt.extra).CheckContract()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidContract)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestGraphSchema_Result(t *testing.T) {
	a, b := map[string]any{"x": 1}, map[string]any{"y": 2}
	reply := map[string]any{"status": 201, "body": "hi"}
	tests := []struct {
		name, extra string
		outputs     map[string]any
		want        any
	}{
		{name: "the value the output names", extra: `,"output":{"value":"a.x"}`, outputs: map[string]any{"a": a, "b": b, "answer": reply}, want: 1},
		{name: "the body of the reply", outputs: map[string]any{"a": a, "b": b, "answer": reply}, want: "hi"},
		{name: "one last node", outputs: map[string]any{"start": a, "b": b}, want: b},
		{name: "several last nodes", outputs: map[string]any{"b": b, "answer": map[string]any{"error": "x"}}, want: map[string]any{"b": b, "answer": map[string]any{"error": "x"}}},
		{name: "nothing ran", outputs: map[string]any{}, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, contractSchema(t, tt.extra).Result(tt.outputs))
		})
	}
}

func TestGraphSchema_AnsweredFailure(t *testing.T) {
	notFound := map[string]any{"answer": map[string]any{"status": float64(404), "body": map[string]any{"message": "no"}}}

	assert.True(t, contractSchema(t, "").AnsweredFailure(notFound))
	assert.False(t, contractSchema(t, `,"output":{"value":"a.x"}`).AnsweredFailure(notFound), "the result is another value")
	assert.False(t, contractSchema(t, "").AnsweredFailure(map[string]any{"answer": map[string]any{"status": 200}}))
}

func TestGraphSchema_ContractInput_LeavesOutWhatTheEngineAdds(t *testing.T) {
	input := map[string]any{"id": 1, HTTPRequestKey: "r", FailureNoticeInputKey: true}

	plain := contractSchema(t, "").ContractInput(input)
	webhook := contractSchema(t, `,"triggerConfig":{"type":"webhook","webhook":{"path":"/x","request":{}}}`).ContractInput(input)

	assert.Equal(t, map[string]any{"id": 1, HTTPRequestKey: "r"}, plain)
	assert.Equal(t, map[string]any{"id": 1}, webhook)
	assert.Len(t, input, 3, "the input itself does not change")
}

func TestGraphSchema_Clone_KeepsContracts(t *testing.T) {
	schema := contractSchema(t, `,"input":{"model":"m","strict":false},"output":{"value":"a","schema":{"type":"object"}},
		"triggerConfig":{"type":"webhook","webhook":{"path":"/x","auth":{"type":"none"},"reply":{"wait":"3s","headers":{"a":"b"}},
		"request":{"query":{"model":"q"},"headers":{"names":["X-A"]}}}}`)

	clone := schema.Clone()

	assert.Equal(t, schema.Input, clone.Input)
	assert.Equal(t, schema.Output, clone.Output)
	assert.Equal(t, schema.TriggerConfig, clone.TriggerConfig)
	clone.TriggerConfig.Webhook.Request.Headers.Names[0] = "changed"
	*clone.Input.Strict = true
	assert.Equal(t, "X-A", schema.TriggerConfig.Webhook.Request.Headers.Names[0])
	assert.False(t, schema.Input.IsStrict())
}

func TestWebhookConfig_BodyLimit(t *testing.T) {
	legacy := &WebhookConfig{Path: "/x"}

	assert.Equal(t, int64(MaxWebhookBody), legacy.BodyLimit(false))
	assert.Equal(t, int64(1<<20), legacy.BodyLimit(true), "a typed input makes it an API")
	assert.Equal(t, int64(5), (&WebhookConfig{Request: &WebhookRequest{MaxBodyBytes: 5}}).BodyLimit(true))
	assert.Equal(t, http.MethodPost, legacy.EffectiveMethod())
}

func TestIsSensitiveName(t *testing.T) {
	for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-Api-Key", "x-hub-signature-256", "access_token", "Client-Secret"} {
		assert.True(t, IsSensitiveName(name), name)
	}
	for _, name := range []string{"X-Request-Id", "Accept-Language", "page"} {
		assert.False(t, IsSensitiveName(name), name)
	}
}

func TestIsParked(t *testing.T) {
	now := time.Now()
	schema := &GraphSchema{Nodes: []*NodeSchema{{ID: "ask", Function: approvalFunctionID}, {ID: "run", Function: "f"}}}
	started := func(thread uint16, node string) JournalEntry {
		return JournalEntry{Type: JournalStepStarted, ThreadID: thread, ExecID: node + "1", FunctionNodeID: node}
	}
	event := func(thread uint16, node string, kind JournalEntryType) JournalEntry {
		return JournalEntry{Type: kind, ThreadID: thread, ExecID: node + "1", FunctionNodeID: node, Timestamp: now}
	}
	sleeping := func(duration string) JournalEntry {
		e := event(0, "run", JournalSleepStarted)
		e.Data = map[string]any{"duration": duration}
		return e
	}
	tests := []struct {
		name    string
		entries []JournalEntry
		want    bool
	}{
		{name: "nothing yet"},
		{name: "a step runs", entries: []JournalEntry{started(0, "run")}},
		{name: "waits for an event", entries: []JournalEntry{started(0, "run"), event(0, "run", JournalAwakeableCreated)}, want: true},
		{name: "the event came", entries: []JournalEntry{started(0, "run"), event(0, "run", JournalAwakeableCreated), event(0, "run", JournalAwakeableResolved)}},
		{name: "one branch waits, another runs", entries: []JournalEntry{started(0, "run"), event(0, "run", JournalAwakeableCreated), started(1, "other")}},
		{name: "the other branch ended", entries: []JournalEntry{started(0, "run"), event(0, "run", JournalAwakeableCreated), started(1, "other"), event(1, "other", JournalThreadDone)}, want: true},
		{name: "long sleep", entries: []JournalEntry{started(0, "run"), sleeping("1h")}, want: true},
		{name: "short sleep", entries: []JournalEntry{started(0, "run"), sleeping("1s")}},
		{name: "approval asked", entries: []JournalEntry{started(0, "ask"), event(0, "ask", JournalStepCompleted)}, want: true},
		{name: "approval answered", entries: []JournalEntry{started(0, "ask"), event(0, "ask", JournalStepCompleted), event(0, "ask", JournalStepCompleted)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsParked(schema, tt.entries, now.Add(10*time.Second)))
		})
	}
}
