package media

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const testFunction = "test"

// replaceFunction puts a function of the test in the package, for a worker to do.
func replaceFunction(t *testing.T, fn mediaFunc) {
	t.Helper()
	functions[testFunction] = fn
	t.Cleanup(func() { delete(functions, testFunction) })
}

func startWorker(ctx context.Context, t *testing.T) http.Handler {
	t.Helper()
	handler, err := NewWorker(ctx, Options{FFmpegPath: "true", FFprobePath: "true"}, "secret")
	require.NoError(t, err)
	return handler
}

func serve(t *testing.T, handler http.Handler) *remoteWorker {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	r := newRemoteWorker(server.URL+"/", "secret")
	r.pause = time.Millisecond
	return r
}

func step(t *testing.T, key string) *workflow.ExecutionInfo {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(map[string]any{"file": "a.mp4"})
	require.NoError(t, err)
	info := workflow.NewExecutionInfo("wf", "e", "", input)
	info.StepKey = key
	return info
}

func TestWorker_ReturnsTheOutputOrTheError(t *testing.T) {
	replaceFunction(t, func(_ context.Context, _ *job, input *workflow.FunctionInput) (map[string]any, error) {
		if input.GetStr("file") != "a.mp4" {
			return nil, errors.New("wrong input")
		}
		return map[string]any{"file": "b.mp4", "size": 7}, nil
	})
	r := serve(t, startWorker(t.Context(), t))

	out, err := r.work(t.Context(), testFunction, step(t, "k"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"file": "b.mp4", "size": 7.0}, out)

	replaceFunction(t, func(context.Context, *job, *workflow.FunctionInput) (map[string]any, error) { return nil, ErrMemory })
	_, err = r.work(t.Context(), testFunction, step(t, "other"))
	assert.EqualError(t, err, ErrMemory.Error())

	replaceFunction(t, func(context.Context, *job, *workflow.FunctionInput) (map[string]any, error) { panic("no") })
	_, err = r.work(t.Context(), testFunction, step(t, "third"))
	assert.ErrorContains(t, err, "panicked")
}

func TestWorker_DoesTheSameStepOnceUnlessItFailed(t *testing.T) {
	var runs atomic.Int32
	replaceFunction(t, func(context.Context, *job, *workflow.FunctionInput) (map[string]any, error) {
		if runs.Add(1) == 1 {
			return nil, errors.New("the first one fails")
		}
		return map[string]any{"file": "b.mp4"}, nil
	})
	r := serve(t, startWorker(t.Context(), t))

	_, err := r.work(t.Context(), testFunction, step(t, "k"))
	require.Error(t, err)
	for range 2 {
		_, err = r.work(t.Context(), testFunction, step(t, "k"))
		require.NoError(t, err)
	}
	assert.EqualValues(t, 2, runs.Load())

	_, err = r.work(t.Context(), testFunction, step(t, "another step"))
	require.NoError(t, err)
	assert.EqualValues(t, 3, runs.Load())
}

// restartingWorker is a worker whose machine fails or starts again at some requests.
type restartingWorker struct {
	t        *testing.T
	handler  http.Handler
	requests int
	at       map[int]string
}

func (w *restartingWorker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.requests++
	switch w.at[w.requests] {
	case "down":
		http.Error(rw, "bad gateway", http.StatusBadGateway)
		return
	case "new machine":
		w.handler = startWorker(w.t.Context(), w.t)
	}
	w.handler.ServeHTTP(rw, r)
}

func TestRemote_SendsAgainWhatAWorkerForgot(t *testing.T) {
	var runs atomic.Int32
	release := make(chan struct{})
	replaceFunction(t, func(context.Context, *job, *workflow.FunctionInput) (map[string]any, error) {
		if runs.Add(1) == 1 {
			<-release // lost with its machine
		}
		return map[string]any{"file": "b.mp4"}, nil
	})
	t.Cleanup(func() { close(release) })
	w := &restartingWorker{t: t, handler: startWorker(t.Context(), t), at: map[int]string{1: "down", 3: "new machine", 4: "down"}}
	r := serve(t, w)
	r.client.Timeout = 200 * time.Millisecond // ends the first wait, as a proxy in the way does

	out, err := r.work(t.Context(), testFunction, step(t, "k"))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"file": "b.mp4"}, out)
	assert.EqualValues(t, 2, runs.Load())
}

func TestRemote_GivesUpWithAReason(t *testing.T) {
	forgets := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			answer(rw, http.StatusNotFound, workState{Status: workUnknown})
			return
		}
		answer(rw, http.StatusOK, workState{Status: workRunning})
	})
	other := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { http.Error(rw, "<html>", http.StatusNotFound) })
	down := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { http.Error(rw, "", http.StatusServiceUnavailable) })
	away := http.RedirectHandler("https://example.com", http.StatusTemporaryRedirect)

	for name, test := range map[string]struct {
		handler http.Handler
		want    error
		text    string
	}{
		"forgets":       {forgets, ErrWorkerForgot, "too little memory"},
		"another site":  {other, ErrWorkerRefused, "404"},
		"down":          {down, ErrWorkerGone, "503"},
		"redirects":     {away, ErrWorkerRefused, "307"},
		"other version": {startWorker(t.Context(), t), ErrWorkerRefused, "does not have the function"},
	} {
		t.Run(name, func(t *testing.T) {
			r := serve(t, test.handler)
			r.patience = 20 * time.Millisecond
			_, err := r.work(t.Context(), "nothing", step(t, "k"))
			require.ErrorIs(t, err, test.want)
			assert.ErrorContains(t, err, test.text)
		})
	}
	_, err := newRemoteWorker("worker:9090", "").work(t.Context(), testFunction, step(t, "k"))
	require.ErrorIs(t, err, ErrWorkerURL)
}

func TestWorker_AsksForItsToken(t *testing.T) {
	_, err := NewWorker(t.Context(), Options{}, "")
	require.ErrorIs(t, err, ErrWorkerToken)

	handler := startWorker(t.Context(), t)
	r := serve(t, handler)
	for _, token := range []string{"", "secre", "secret2"} {
		r.token = token
		_, err := r.work(t.Context(), testFunction, step(t, "k"))
		require.ErrorIs(t, err, ErrWorkerRefused, token)
		assert.ErrorContains(t, err, "token")
	}
	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	assert.Equal(t, http.StatusOK, health.Code)
	assert.NotContains(t, health.Body.String(), "secret")
}

func TestPackage_WithAWorkerDoesNothingHere(t *testing.T) {
	server := httptest.NewServer(startWorker(t.Context(), t))
	t.Cleanup(server.Close)
	pkg := New(Options{WorkerURL: server.URL, WorkerToken: "secret", FFmpegPath: "/nowhere/ffmpeg"})

	info := step(t, "k")
	done := make(chan workflow.FunctionOutput, 1)
	info.Finish = func(out workflow.FunctionOutput) { done <- out }
	_, err := pkg.Functions[0].Function(info)
	require.NoError(t, err)
	out := <-done
	// The worker has no store in this test, so its own error shows who did the work.
	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.NotContains(t, strings.ToLower(out.Data["error"].(string)), "not installed")
}
