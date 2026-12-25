package fuse_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// taskEngine gives out steps and keeps what workers answer.
type taskEngine struct {
	*httptest.Server
	mu       sync.Mutex
	queue    []string // the functions of the steps to give out
	lease    string
	refuse   int // status for every take
	answers  chan answer
	statuses map[string][]int // the next replies of an action, 200 when there is none
}

type answer struct {
	action string
	taskID string
	body   fuse.WorkerResultRequest
}

func newTaskEngine(t *testing.T, functions ...string) *taskEngine {
	t.Helper()
	e := &taskEngine{queue: functions, lease: "1m0s", answers: make(chan answer, 100), statuses: map[string][]int{}}
	e.Server = httptest.NewServer(e)
	t.Cleanup(e.Close)
	return e
}

func (e *taskEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/worker/take" {
		e.take(w, r)
		return
	}
	parts := strings.Split(r.URL.Path, "/") // /v1/worker/tasks/{id}/{action}
	var body fuse.WorkerResultRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	action := parts[5]
	e.mu.Lock()
	status := http.StatusOK
	if next := e.statuses[action]; len(next) > 0 {
		status, e.statuses[action] = next[0], next[1:]
	}
	e.mu.Unlock()
	e.answers <- answer{action: action, taskID: parts[4], body: body}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, "{}")
}

func (e *taskEngine) take(w http.ResponseWriter, r *http.Request) {
	var req fuse.TakeWorkerTasksRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	e.mu.Lock()
	refuse := e.refuse
	n := min(req.Max, len(e.queue))
	reply := fuse.TakeWorkerTasksResponse{Lease: e.lease}
	for _, function := range e.queue[:n] {
		reply.Tasks = append(reply.Tasks, fuse.WorkerTask{
			TaskID: strconv.Itoa(len(e.queue)), LeaseToken: "lease", FunctionID: function, Input: map[string]any{"order": 7, "file": "out.csv"},
		})
		e.queue = e.queue[1:]
	}
	e.mu.Unlock()
	if refuse != 0 {
		w.WriteHeader(refuse)
		return
	}
	if n == 0 {
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Millisecond):
		}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func (e *taskEngine) next(t *testing.T) answer {
	t.Helper()
	select {
	case a := <-e.answers:
		return a
	case <-time.After(10 * time.Second):
		require.Fail(t, "the worker sent nothing")
		return answer{}
	}
}

// startWorker runs a worker and returns what stops it and gives the result of Run.
func startWorker(t *testing.T, e *taskEngine, options fuse.WorkerOptions, handle fuse.WorkerHandler) (stop func() error) {
	t.Helper()
	client, err := fuse.NewClient(e.URL)
	require.NoError(t, err)
	options.Logger = slog.New(slog.DiscardHandler)
	w := client.NewWorker("acme/erp", options)
	w.Handle("find", handle)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	return sync.OnceValue(func() error { cancel(); return <-done })
}

func TestWorker_SendsWhatTheHandlerReturns(t *testing.T) {
	tests := []struct {
		name     string
		function string
		handle   fuse.WorkerHandler
		want     fuse.WorkerResultRequest
	}{
		{
			name: "output and a file", function: "find",
			handle: func(_ context.Context, task *fuse.Task) (map[string]any, error) {
				var input struct{ Order int }
				if err := task.DecodeInput(&input); err != nil {
					return nil, err
				}
				task.SaveFile("out.csv", []byte("a,b"))
				return map[string]any{"order": input.Order}, nil
			},
			want: fuse.WorkerResultRequest{Status: "success", Data: map[string]any{"order": 7.0}, Files: []fuse.WorkerResultFile{{File: "out.csv", ContentBase64: []byte("a,b")}}},
		},
		{
			name: "error", function: "find",
			handle: func(context.Context, *fuse.Task) (map[string]any, error) { return nil, errors.New("no such order") },
			want:   fuse.WorkerResultRequest{Status: "error", Data: map[string]any{"error": "no such order"}},
		},
		{
			name: "panic", function: "find",
			handle: func(context.Context, *fuse.Task) (map[string]any, error) { panic("boom") },
			want:   fuse.WorkerResultRequest{Status: "error", Data: map[string]any{"error": "the worker panicked: boom"}},
		},
		{
			name: "function without a handler", function: "other",
			want: fuse.WorkerResultRequest{Status: "error", Data: map[string]any{"error": "the worker has no handler for other"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTaskEngine(t, tt.function)
			stop := startWorker(t, e, fuse.WorkerOptions{}, tt.handle)

			got := e.next(t)

			tt.want.LeaseToken = "lease"
			assert.Equal(t, "result", got.action)
			assert.Equal(t, tt.want, got.body)
			assert.NoError(t, stop())
		})
	}
}

func TestWorker_RepeatsAResultThatDidNotArrive(t *testing.T) {
	e := newTaskEngine(t, "find")
	e.statuses["result"] = []int{http.StatusBadGateway}
	calls := 0
	startWorker(t, e, fuse.WorkerOptions{}, func(context.Context, *fuse.Task) (map[string]any, error) {
		calls++
		return map[string]any{"ok": true}, nil
	})

	first, second := e.next(t), e.next(t)

	assert.Equal(t, first, second)
	assert.Equal(t, 1, calls, "the step is not done again")
}

func TestWorker_AResultTheEngineRefusesFailsTheStep(t *testing.T) {
	e := newTaskEngine(t, "find")
	e.statuses["result"] = []int{http.StatusRequestEntityTooLarge}
	startWorker(t, e, fuse.WorkerOptions{}, func(context.Context, *fuse.Task) (map[string]any, error) { return nil, nil })

	assert.Equal(t, "success", e.next(t).body.Status)
	refused := e.next(t)

	assert.Equal(t, "error", refused.body.Status)
	assert.Contains(t, refused.body.Data["error"], "refused the result")
}

func TestWorker_DoesNoMoreThanItsConcurrency(t *testing.T) {
	e := newTaskEngine(t, "find", "find", "find", "find", "find")
	var mu sync.Mutex
	running, most := 0, 0
	startWorker(t, e, fuse.WorkerOptions{Concurrency: 2}, func(context.Context, *fuse.Task) (map[string]any, error) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return nil, nil
	})

	for range 5 {
		assert.Equal(t, "result", e.next(t).action)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, most)
}

func TestWorker_StopsAStepItLost(t *testing.T) {
	e := newTaskEngine(t, "find")
	e.lease = "60ms"
	e.statuses["heartbeat"] = []int{http.StatusOK, http.StatusConflict}
	stopped := make(chan struct{})
	stop := startWorker(t, e, fuse.WorkerOptions{}, func(ctx context.Context, _ *fuse.Task) (map[string]any, error) {
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})

	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the step goes on")
	}
	require.NoError(t, stop())
	close(e.answers)
	for a := range e.answers {
		assert.Equal(t, "heartbeat", a.action, "a lost step has no result")
	}
}

func TestWorker_Shutdown(t *testing.T) {
	tests := []struct {
		name       string
		timeout    time.Duration
		wantAction string
	}{
		{name: "waits for the step", timeout: 10 * time.Second, wantAction: "result"},
		{name: "gives a long step back", timeout: time.Millisecond, wantAction: "release"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newTaskEngine(t, "find")
			started := make(chan struct{})
			stop := startWorker(t, e, fuse.WorkerOptions{ShutdownTimeout: tt.timeout}, func(ctx context.Context, _ *fuse.Task) (map[string]any, error) {
				close(started)
				select {
				case <-ctx.Done():
				case <-time.After(300 * time.Millisecond):
				}
				return nil, ctx.Err()
			})
			<-started

			require.NoError(t, stop())

			assert.Equal(t, tt.wantAction, e.next(t).action)
		})
	}
}

func TestWorker_Run_EndsWhenTheEngineRefusesTheKey(t *testing.T) {
	e := newTaskEngine(t)
	e.refuse = http.StatusForbidden
	client, err := fuse.NewClient(e.URL)
	require.NoError(t, err)
	w := client.NewWorker("acme/erp", fuse.WorkerOptions{})
	require.Error(t, w.Run(t.Context()), "a worker without handlers does nothing")
	w.Handle("find", nil)

	assert.True(t, fuse.IsForbidden(w.Run(t.Context())))
}
