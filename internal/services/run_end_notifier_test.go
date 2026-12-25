package services

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type runEndFixture struct {
	*DefaultRunEndNotifier
	ends      *repositories.MemoryRunEndRepository
	workflows repositories.WorkflowRepository
}

func newRunEndFixture(t *testing.T, engineNotify string) *runEndFixture {
	t.Helper()
	store := secrets.NewMemorySecretStore()
	require.NoError(t, store.Set(context.Background(), secrets.Scope{Environment: "prod"}, "hook-key", noticeSecret))
	f := &runEndFixture{ends: repositories.NewMemoryRunEndRepository(), workflows: repositories.NewMemoryWorkflowRepository()}
	n, err := NewRunEndNotifier(RunEndNotifierOptions{
		Ends: f.ends, Workflows: f.workflows, Secrets: store, EngineNotify: engineNotify, Environment: "prod",
	})
	require.NoError(t, err)
	n.retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	f.DefaultRunEndNotifier = n
	t.Cleanup(func() { _ = n.Stop(context.Background()) })
	return f
}

// ended stores a run that ended in state and follows onEnd.
func (f *runEndFixture) ended(t *testing.T, state internalworkflow.State, onEnd []internalworkflow.RunEndNotify, input map[string]any) *internalworkflow.Workflow {
	t.Helper()
	schema := &internalworkflow.GraphSchema{
		ID: "orders", Name: "Daily orders", RunMetadata: map[string]string{"client": "{{input.client}}"},
		Nodes: []*internalworkflow.NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}},
		Edges: []*internalworkflow.EdgeSchema{{ID: "e1", From: "start", To: "end"}},
	}
	if onEnd != nil {
		schema.OnEnd = &internalworkflow.OnEndConfig{Notify: onEnd}
	}
	graph, err := internalworkflow.NewGraph(schema)
	require.NoError(t, err)
	wf := internalworkflow.New(workflow.NewID(), graph, "prod")
	wf.SetTriggerInput(input)
	wf.SetRunMetadata(input)
	wf.Trigger()
	wf.SetState(state)
	require.NoError(t, f.workflows.Save(wf))
	return wf
}

func (f *runEndFixture) record(t *testing.T, wf *internalworkflow.Workflow) {
	t.Helper()
	recorded, err := f.Record(wf, "pay", "card refused")
	require.NoError(t, err)
	require.True(t, recorded)
}

// settled waits until no notice of the run is pending and returns its endings.
func (f *runEndFixture) settled(t *testing.T, id workflow.ID) []*runend.End {
	t.Helper()
	var ends []*runend.End
	require.Eventually(t, func() bool {
		var err error
		ends, err = f.ends.FindByWorkflow(id.String())
		require.NoError(t, err)
		for _, e := range ends {
			for _, n := range e.Notices {
				if n.Status == runend.StatusPending {
					return false
				}
			}
		}
		return len(ends) > 0
	}, 5*time.Second, 5*time.Millisecond)
	return ends
}

func to(url string) []internalworkflow.RunEndNotify {
	return []internalworkflow.RunEndNotify{{URL: url, Secret: "{{secret:hook-key}}"}}
}

func TestRunEndNotifier_SendsASignedNoticeForEveryResult(t *testing.T) {
	for _, state := range []internalworkflow.State{internalworkflow.StateFinished, internalworkflow.StateError, internalworkflow.StateCancelled} {
		t.Run(state.String(), func(t *testing.T) {
			hook := newReceiver(t, nil)
			f := newRunEndFixture(t, "")
			wf := f.ended(t, state, []internalworkflow.RunEndNotify{{
				URL: hook.URL + "/runs", Secret: "{{secret:hook-key}}", Headers: map[string]string{"x-key": "{{secret:hook-key}}"},
			}}, map[string]any{"client": "acme"})
			f.record(t, wf)

			f.Deliver(wf.ID())
			end := f.settled(t, wf.ID())[0]

			assert.Equal(t, runend.StatusSent, end.Notices[0].Status)
			assert.NotNil(t, end.Notices[0].SentAt)
			require.Len(t, hook.requests(), 1)
			got := hook.requests()[0]
			assert.Equal(t, "/runs", got.path)
			assert.Equal(t, noticeSecret, got.header.Get("X-Key"))
			assert.Equal(t, "true", got.header.Get(FailureNoticeHeader))
			assert.Equal(t, end.MessageID(), got.header.Get("webhook-id"))
			receiver, err := standardwebhooks.NewWebhookRaw([]byte(noticeSecret))
			require.NoError(t, err)
			require.NoError(t, receiver.Verify([]byte(got.body), got.header))
			assert.Error(t, receiver.Verify([]byte(got.body+" "), got.header), "a changed body is refused")

			var payload runEndPayload
			require.NoError(t, json.Unmarshal([]byte(got.body), &payload))
			assert.Equal(t, "workflow.ended", payload.Type)
			assert.True(t, end.EndedAt.Equal(payload.Timestamp))
			want := runEndData{
				WorkflowID: wf.ID().String(), SchemaID: "orders", WorkflowName: "Daily orders", Environment: "prod",
				Status: state.String(), Metadata: map[string]string{"client": "acme"},
			}
			if state == internalworkflow.StateError {
				want.NodeID, want.Error = "pay", "card refused"
			}
			assert.Equal(t, want, payload.Data)
		})
	}
}

func TestRunEndNotifier_Base64SecretWorksWithOtherLibraries(t *testing.T) {
	secret := internalworkflow.RunEndSecretPrefix + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef01234567"))
	hook := newReceiver(t, nil)
	f := newRunEndFixture(t, "")
	wf := f.ended(t, internalworkflow.StateFinished, []internalworkflow.RunEndNotify{{URL: hook.URL, Secret: secret}}, nil)
	f.record(t, wf)

	f.Deliver(wf.ID())
	f.settled(t, wf.ID())

	receiver, err := standardwebhooks.NewWebhook(secret)
	require.NoError(t, err)
	require.Len(t, hook.requests(), 1)
	assert.NoError(t, receiver.Verify([]byte(hook.requests()[0].body), hook.requests()[0].header))
}

func TestRunEndNotifier_EngineListIsToldBesidesTheOwnList(t *testing.T) {
	engine, own := newReceiver(t, nil), newReceiver(t, nil)
	f := newRunEndFixture(t, `[{"url":"`+engine.URL+`","secret":"{{secret:hook-key}}"}]`)

	both := f.ended(t, internalworkflow.StateFinished, to(own.URL), nil)
	empty := f.ended(t, internalworkflow.StateFinished, []internalworkflow.RunEndNotify{}, nil)
	for _, wf := range []*internalworkflow.Workflow{both, empty} {
		f.record(t, wf)
		f.Deliver(wf.ID())
		f.settled(t, wf.ID())
	}

	assert.Len(t, own.requests(), 1)
	assert.Len(t, engine.requests(), 2, "a workflow cannot turn the list of the engine off")
}

func TestRunEndNotifier_RepeatsTheSameMessage(t *testing.T) {
	hook := newReceiver(t, func(call int) int {
		if call < 3 {
			return http.StatusBadGateway
		}
		return http.StatusOK
	})
	f := newRunEndFixture(t, "")
	wf := f.ended(t, internalworkflow.StateFinished, to(hook.URL), nil)
	f.record(t, wf)

	f.Deliver(wf.ID())
	notice := f.settled(t, wf.ID())[0].Notices[0]

	assert.Equal(t, runend.StatusSent, notice.Status)
	assert.Equal(t, 3, notice.Attempts)
	assert.Empty(t, notice.Error)
	got := hook.requests()
	require.Len(t, got, 3)
	assert.Equal(t, got[0].header.Get("webhook-id"), got[2].header.Get("webhook-id"))
	assert.Equal(t, got[0].body, got[2].body)
}

func TestRunEndNotifier_GivesUp(t *testing.T) {
	tests := []struct {
		name     string
		secret   string
		calls    int
		attempts int
	}{
		{name: "the receiver never accepts", secret: "{{secret:hook-key}}", calls: 3, attempts: 3},
		{name: "the secret does not exist", secret: "{{secret:other}}", attempts: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hook := newReceiver(t, func(int) int { return http.StatusFound })
			f := newRunEndFixture(t, "")
			wf := f.ended(t, internalworkflow.StateFinished, []internalworkflow.RunEndNotify{{URL: hook.URL, Secret: tt.secret}}, nil)
			f.record(t, wf)

			f.Deliver(wf.ID())
			notice := f.settled(t, wf.ID())[0].Notices[0]

			assert.Equal(t, runend.StatusFailed, notice.Status)
			assert.Equal(t, tt.attempts, notice.Attempts)
			assert.NotEmpty(t, notice.Error)
			assert.NotContains(t, notice.Error, noticeSecret)
			assert.Len(t, hook.requests(), tt.calls)
		})
	}
}

func TestRunEndNotifier_ARunThatEndsAgainIsToldAgain(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newRunEndFixture(t, "")
	wf := f.ended(t, internalworkflow.StateError, to(hook.URL), nil)
	f.record(t, wf)

	repeated, err := f.Record(wf, "pay", "card refused")
	require.NoError(t, err)
	assert.False(t, repeated, "the same end, as after a crash")

	wf.SetState(internalworkflow.StateRunning)
	wf.SetState(internalworkflow.StateFinished)
	f.record(t, wf)
	f.Deliver(wf.ID())
	ends := f.settled(t, wf.ID())

	require.Len(t, ends, 2)
	assert.Equal(t, "finished", ends[1].State)
	assert.Empty(t, ends[1].Error, "the error of the first end")
	assert.NotEqual(t, ends[0].MessageID(), ends[1].MessageID())
	assert.Len(t, hook.requests(), 2)
}

func TestRunEndNotifier_Start_SendsWhatAStoppedEngineLeft(t *testing.T) {
	hook := newReceiver(t, nil)
	f := newRunEndFixture(t, "")
	wf := f.ended(t, internalworkflow.StateFinished, to(hook.URL), nil)
	f.record(t, wf)

	f.Start()

	assert.Equal(t, runend.StatusSent, f.settled(t, wf.ID())[0].Notices[0].Status)
	assert.Len(t, hook.requests(), 1)
}

func TestRunEndNotifier_TwoReplicasSendOnce(t *testing.T) {
	hook := newReceiver(t, nil)
	a, b := newRunEndFixture(t, ""), newRunEndFixture(t, "")
	b.Ends, b.Workflows = a.Ends, a.Workflows
	wf := a.ended(t, internalworkflow.StateFinished, to(hook.URL), nil)
	a.record(t, wf)

	a.Deliver(wf.ID())
	b.Deliver(wf.ID())
	a.settled(t, wf.ID())
	require.NoError(t, a.Stop(context.Background()))
	require.NoError(t, b.Stop(context.Background()))

	assert.Len(t, hook.requests(), 1)
}

func TestRunEndNotifier_NobodyIsTold(t *testing.T) {
	marked := map[string]any{internalworkflow.FailureNoticeInputKey: true}
	tests := []struct {
		name   string
		engine string
		input  map[string]any
	}{
		{name: "no destination"},
		{name: "started by a notice", engine: `[{"url":"http://127.0.0.1:1","secret":"s"}]`, input: marked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newRunEndFixture(t, tt.engine)

			recorded, err := f.Record(f.ended(t, internalworkflow.StateFinished, nil, tt.input), "", "")

			require.NoError(t, err)
			assert.False(t, recorded)
		})
	}
}

func TestRunEndNotifier_DestinationRemovedBeforeSending(t *testing.T) {
	f := newRunEndFixture(t, "")
	wf := f.ended(t, internalworkflow.StateFinished, nil, nil)
	_, err := f.ends.Create(&runend.End{WorkflowID: wf.ID(), Sequence: 1, Notices: []runend.Notice{{Source: runend.SourceEngine, Status: runend.StatusPending}}})
	require.NoError(t, err)

	f.Deliver(wf.ID())

	notice := f.settled(t, wf.ID())[0].Notices[0]
	assert.Equal(t, runend.StatusFailed, notice.Status)
	assert.Equal(t, 1, notice.Attempts, "trying again cannot help")
}

func TestNewRunEndNotifier_InvalidList(t *testing.T) {
	for _, value := range []string{`{`, `[{"url":"ftp://example.com","secret":"hunter2"}]`, `[{"url":"https://example.com"}]`} {
		_, err := NewRunEndNotifier(RunEndNotifierOptions{EngineNotify: value})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "RUN_END_NOTIFY")
		assert.NotContains(t, err.Error(), "hunter2")
	}
}
