package runwait_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRun(t *testing.T) *internalworkflow.Workflow {
	t.Helper()
	var schema internalworkflow.GraphSchema
	require.NoError(t, json.Unmarshal([]byte(`{"id":"s","name":"s","nodes":[{"id":"a","function":"f"},{"id":"b","function":"f"}],"edges":[{"id":"e","from":"a","to":"b"}]}`), &schema))
	graph, err := internalworkflow.NewGraph(&schema)
	require.NoError(t, err)
	return internalworkflow.New(workflow.NewID(), graph, "default")
}

func TestPoll_ReadsAgainWhenTheHubSaysSo(t *testing.T) {
	// Arrange
	hub := runwait.NewHub()
	var ready atomic.Bool
	var reads atomic.Int32
	go func() {
		time.Sleep(20 * time.Millisecond)
		ready.Store(true)
		hub.Changed("other")
		hub.Changed("wf")
	}()
	start := time.Now()

	// Act
	got, err := runwait.Poll(context.Background(), hub, "wf", 5*time.Second, func() (string, bool, error) {
		reads.Add(1)
		return "value", ready.Load(), nil
	})

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "value", got)
	assert.Less(t, time.Since(start), time.Second)
	assert.GreaterOrEqual(t, reads.Load(), int32(2))
}

func TestPoll_EndsWithTheWaitOrTheCaller(t *testing.T) {
	never := func() (int, bool, error) { return 7, false, nil }

	got, err := runwait.Poll(context.Background(), nil, "wf", 60*time.Millisecond, never)
	require.NoError(t, err)
	assert.Equal(t, 7, got)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = runwait.Poll(ctx, nil, "wf", time.Minute, never)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestWaiter_Wait(t *testing.T) {
	tests := []struct {
		name      string
		arrange   func(wf *internalworkflow.Workflow)
		wantState internalworkflow.State
		answered  bool
		wantErr   string
	}{
		{name: "finished", arrange: func(wf *internalworkflow.Workflow) { wf.SetState(internalworkflow.StateFinished) }, wantState: internalworkflow.StateFinished, answered: true},
		{name: "failed", arrange: func(wf *internalworkflow.Workflow) { wf.Fail("boom") }, wantState: internalworkflow.StateError, answered: true, wantErr: "boom"},
		{name: "still running", arrange: func(wf *internalworkflow.Workflow) { wf.SetState(internalworkflow.StateRunning) }, wantState: internalworkflow.StateRunning},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workflows, journals := repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryJournalRepository()
			wf := newRun(t)
			tt.arrange(wf)
			require.NoError(t, workflows.Save(wf))
			require.NoError(t, journals.Append(wf.ID().String(), wf.Journal().Entries()...))
			waiter := runwait.NewWaiter(nil, workflows, journals, 80*time.Millisecond)

			run, err := waiter.Wait(context.Background(), wf.ID().String(), time.Hour)

			require.NoError(t, err)
			assert.Equal(t, tt.wantState, run.State)
			assert.Equal(t, tt.answered, run.Answered())
			assert.Equal(t, tt.wantErr, run.Error)
		})
	}
}

func TestWaiter_Wait_UnknownWorkflow(t *testing.T) {
	waiter := runwait.NewWaiter(nil, repositories.NewMemoryWorkflowRepository(), repositories.NewMemoryJournalRepository(), time.Second)

	_, err := waiter.Wait(context.Background(), "nope", 0)

	assert.True(t, errors.Is(err, repositories.ErrWorkflowNotFound))
}
