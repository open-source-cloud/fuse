package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

func onFailureSchema(notify ...FailureNotify) *GraphSchema {
	return &GraphSchema{
		ID: "orders", Name: "Orders", Nodes: []*NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "end", Function: "fuse/pkg/debug/nil"}}, Edges: []*EdgeSchema{{ID: "e1", From: "start", To: "end"}},
		OnFailure: &OnFailureConfig{Notify: append([]FailureNotify{}, notify...)},
	}
}

func TestGraphSchema_Validate_OnFailure(t *testing.T) {
	email := map[string]any{"from": "a@example.com", "to": "b@example.com"}
	tests := []struct {
		name    string
		notify  []FailureNotify
		wantErr string
	}{
		{name: "empty list turns notices off", notify: []FailureNotify{}},
		{name: "email", notify: []FailureNotify{{Channel: NotifyEmail, Input: email}}},
		{name: "webhook from a secret", notify: []FailureNotify{{Channel: NotifyWebhook, Input: map[string]any{"url": "{{secret:hook}}"}}}},
		{name: "unknown channel", notify: []FailureNotify{{Channel: "pager", Input: email}}, wantErr: "channel must be"},
		{name: "missing input", notify: []FailureNotify{{Channel: NotifyTelegram, Input: map[string]any{"token": "hunter2"}}}, wantErr: `needs the input "chatId"`},
		{name: "webhook that is not http", notify: []FailureNotify{{Channel: NotifyWebhook, Input: map[string]any{"url": "file:///etc/passwd"}}}, wantErr: "http or https"},
		{name: "too many", notify: make([]FailureNotify, maxFailureNotify+1), wantErr: "at most"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := onFailureSchema(tt.notify...).Validate()

			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidFailureNotify)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestGraphSchema_Clone_OnFailureIsIndependent(t *testing.T) {
	original := onFailureSchema(FailureNotify{Channel: NotifyWebhook, Input: map[string]any{"url": "https://example.com"}})

	clone := original.Clone()
	clone.OnFailure.Notify[0].Input["url"] = "https://other.example.com"

	assert.Equal(t, "https://example.com", original.OnFailure.Notify[0].Input["url"])
}

func TestWorkflow_StartedByFailureNotice(t *testing.T) {
	graph, err := NewGraph(onFailureSchema())
	require.NoError(t, err)
	marked := map[string]any{FailureNoticeInputKey: true}

	t.Run("ordinary input", func(t *testing.T) {
		wf := New(pkgworkflow.NewID(), graph, "default")
		wf.SetTriggerInput(map[string]any{"order": 1})
		wf.Trigger()
		assert.False(t, wf.StartedByFailureNotice())
	})
	t.Run("marked input", func(t *testing.T) {
		wf := New(pkgworkflow.NewID(), graph, "default")
		wf.SetTriggerInput(marked)
		wf.Trigger()
		assert.True(t, wf.StartedByFailureNotice())
	})
	t.Run("after a restart only the journal knows", func(t *testing.T) {
		before := New(pkgworkflow.NewID(), graph, "default")
		before.SetTriggerInput(marked)
		before.Trigger()
		after := New(before.ID(), graph, "default")
		after.Journal().LoadFrom(before.Journal().Entries())
		assert.True(t, after.StartedByFailureNotice())
	})
	t.Run("replay of a notice that did not start yet", func(t *testing.T) {
		wf := New(pkgworkflow.NewID(), graph, "default")
		wf.Journal().Append(JournalEntry{Type: JournalReplayInput, Input: marked})
		assert.True(t, wf.StartedByFailureNotice())
	})
	t.Run("accepted and not started yet", func(t *testing.T) {
		before := New(pkgworkflow.NewID(), graph, "default")
		before.Accept(marked)
		after := New(before.ID(), graph, "default")
		after.Journal().LoadFrom(before.Journal().Entries())
		assert.True(t, after.StartedByFailureNotice())
	})
}
