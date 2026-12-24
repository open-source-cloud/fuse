package repotest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/sessiontestsuite"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// AgentSessions runs adk-go's own checks for session services on a repository. newRepo returns an
// empty one.
func AgentSessions(t *testing.T, newRepo func(t *testing.T) repositories.AgentRepository) {
	t.Helper()
	sessiontestsuite.RunServiceTests(t, sessiontestsuite.SuiteOptions{
		SupportsUserProvidedSessionID: true,
		ChecksRequestedAuthConfigs:    true,
	}, func(t *testing.T) session.Service {
		return agents.NewSessionService(newRepo(t))
	})
}

// Agents checks what adk-go's suite does not: two executors on one session, runs and tool calls.
// newWorkflow stores a workflow and returns its id.
func Agents(t *testing.T, repo repositories.AgentRepository, newWorkflow func(t *testing.T) workflow.ID) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newRun := func(t *testing.T) agents.RunKey {
		t.Helper()
		key := agents.RunKey{WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1)}
		_, err := repo.StartRun(ctx, key, now)
		require.NoError(t, err)
		return key
	}

	t.Run("one of two executors appends an event", func(t *testing.T) {
		key := agents.SessionKey{App: "app", User: "user", ID: workflow.NewID().String()}
		require.NoError(t, repo.CreateSession(ctx, agents.Session{Key: key, WorkflowID: newWorkflow(t), UpdatedAt: now}))
		var stored, refused atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				err := repo.AppendEvent(ctx, key, agents.Event{Sequence: 1, ID: workflow.NewID().String(), Author: "a", OccurredAt: now, Payload: []byte("{}")}, nil)
				if err == nil {
					stored.Add(1)
				} else if assert.ErrorIs(t, err, agents.ErrConflict) {
					refused.Add(1)
				}
			})
		}
		wg.Wait()

		assert.Equal(t, int32(1), stored.Load())
		assert.Equal(t, int32(7), refused.Load())
		events, err := repo.Events(ctx, key, agents.EventFilter{})
		require.NoError(t, err)
		assert.Len(t, events, 1)
	})

	t.Run("a session cannot be created twice", func(t *testing.T) {
		s := agents.Session{Key: agents.SessionKey{App: "app", User: "user", ID: workflow.NewID().String()}, UpdatedAt: now}
		require.NoError(t, repo.CreateSession(ctx, s))
		assert.ErrorIs(t, repo.CreateSession(ctx, s), agents.ErrSessionExists)
	})

	t.Run("a run adds up over its processes", func(t *testing.T) {
		key := newRun(t)
		require.NoError(t, repo.AddUsage(ctx, key, llm.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}, time.Second))
		require.NoError(t, repo.AddUsage(ctx, key, llm.Usage{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6}, 1500*time.Millisecond))

		run, err := repo.StartRun(ctx, key, now.Add(time.Hour))

		require.NoError(t, err)
		assert.Equal(t, &agents.Run{
			Key: key, StartedAt: now, Worked: 2500 * time.Millisecond,
			Usage: llm.Usage{PromptTokens: 15, CompletionTokens: 3, TotalTokens: 18},
		}, run)
	})

	t.Run("an unknown run", func(t *testing.T) {
		key := agents.RunKey{WorkflowID: newWorkflow(t), ExecID: workflow.NewExecID(1)}
		assert.ErrorIs(t, repo.AddUsage(ctx, key, llm.Usage{}, 0), agents.ErrRunNotFound)
		assert.ErrorIs(t, repo.StartCall(ctx, agents.ToolCall{Run: key, Turn: 1, CallID: "a", StartedAt: now}), agents.ErrRunNotFound)
		calls, err := repo.Calls(ctx, key)
		require.NoError(t, err)
		assert.Empty(t, calls)
	})

	t.Run("a tool call starts and ends once", func(t *testing.T) {
		run := newRun(t)
		first := agents.ToolCall{Run: run, Turn: 1, CallID: "a", Tool: "t", Fingerprint: "f1", StartedAt: now, Status: agents.CallRunning}
		second := agents.ToolCall{Run: run, Turn: 2, CallID: "a", Tool: "t", Fingerprint: "f2", StartedAt: now, Status: agents.CallRunning}
		require.NoError(t, repo.StartCall(ctx, first))
		require.NoError(t, repo.StartCall(ctx, second))
		assert.ErrorIs(t, repo.StartCall(ctx, first), agents.ErrConflict)

		end := now.Add(time.Second)
		first.Status, first.FinishedAt, first.Result = agents.CallSucceeded, &end, []byte(`{"n":1}`)
		require.NoError(t, repo.FinishCall(ctx, first))
		late := first
		late.Status, late.Result, late.Error = agents.CallUnknown, nil, "cut off"
		assert.ErrorIs(t, repo.FinishCall(ctx, late), agents.ErrConflict)

		calls, err := repo.Calls(ctx, run)
		require.NoError(t, err)
		assert.Equal(t, []agents.ToolCall{first, second}, calls)
	})

	t.Run("a wait is open until its call ends", func(t *testing.T) {
		run := newRun(t)
		wake := now.Add(time.Hour)
		newWait := func(callID string) agents.Wait {
			return agents.Wait{
				Call:   agents.ToolCall{Run: run, Turn: 1, CallID: callID, Tool: "t", Fingerprint: "f", StartedAt: now, Status: agents.CallRunning},
				ExecID: workflow.NewExecID(1), FunctionID: "fuse/pkg/system/sleep", State: agents.WaitRequested,
				Input: []byte(`{"duration":"1h"}`), Bound: []byte(`{}`),
			}
		}
		first, second := newWait("a"), newWait("b")
		first.WakeAt, first.Restartable, first.Reference = &wake, true, "ref"
		require.NoError(t, repo.StartWait(ctx, first))
		require.NoError(t, repo.StartWait(ctx, second))
		assert.ErrorIs(t, repo.StartWait(ctx, newWait("a")), agents.ErrConflict)
		require.NoError(t, repo.SetWaitState(ctx, second.ExecID, agents.WaitAccepted))
		second.State = agents.WaitAccepted

		open, err := repo.Waits(ctx, run)
		require.NoError(t, err)
		assert.Equal(t, []agents.Wait{first, second}, open)
		found, err := repo.FindWait(ctx, run.WorkflowID, second.ExecID)
		require.NoError(t, err)
		assert.Equal(t, &second, found)
		_, err = repo.FindWait(ctx, newWorkflow(t), second.ExecID)
		assert.ErrorIs(t, err, agents.ErrWaitNotFound, "waits of another workflow")

		end := now.Add(time.Second)
		done := first.Call
		done.Status, done.FinishedAt, done.Result = agents.CallSucceeded, &end, []byte(`{}`)
		require.NoError(t, repo.FinishCall(ctx, done))
		open, err = repo.Waits(ctx, run)
		require.NoError(t, err)
		assert.Equal(t, []agents.Wait{second}, open)
		_, err = repo.FindWait(ctx, run.WorkflowID, first.ExecID)
		assert.ErrorIs(t, err, agents.ErrWaitNotFound)
	})
}
