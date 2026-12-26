package media

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// The states of the work that an engine sent to a worker
const (
	workRunning = "running"
	workDone    = "done"
	workFailed  = "failed"
	// workUnknown is what an engine hears of work that the worker does not have, or has no more.
	workUnknown = "unknown"
)

const (
	workPath = "/work/"
	// maxWorkBytes is for one request: a page of animate may come inside it.
	maxWorkBytes = 32 << 20
	// answerWait is how long a question about running work waits for its end. The questions are what
	// keeps the machine of a worker awake, where machines sleep without requests.
	answerWait = 10 * time.Second
	// keepResult is how long a worker remembers how work ended.
	keepResult = time.Hour
)

// ErrWorkerToken is returned when a worker is made without a token
var ErrWorkerToken = errors.New("MEDIA_WORKER_TOKEN is required: without it, anyone who reaches the worker could use it")

// workRequest is one node for a worker.
type workRequest struct {
	Function string         `json:"function"`
	Input    map[string]any `json:"input"`
}

// workState is how a node stands.
type workState struct {
	Status string         `json:"status"`
	Output map[string]any `json:"output,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// worker does the nodes of engines that run on other machines (ADR-0114). It keeps them in memory
// only: an engine sends again what a worker forgot.
type worker struct {
	pkg   *mediaPkg
	token string
	// jobs is the context of the work, which goes on after the request that brought it.
	jobs context.Context

	mu   sync.Mutex
	work map[string]*remoteWork
}

type remoteWork struct {
	ended chan struct{} // closed when state and at are final
	state workState
	at    time.Time
}

func (w *remoteWork) running() bool {
	select {
	case <-w.ended:
		return false
	default:
		return true
	}
}

// NewWorker returns the HTTP handler that does the media nodes of other engines, until ctx ends.
func NewWorker(ctx context.Context, opts Options, token string) (http.Handler, error) {
	if token == "" {
		return nil, ErrWorkerToken
	}
	opts.WorkerURL = "" // the work is done here
	w := &worker{pkg: newMediaPkg(opts), token: token, jobs: ctx, work: map[string]*remoteWork{}}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT "+workPath+"{id}", w.start)
	mux.HandleFunc("GET "+workPath+"{id}", w.ask)
	healthy := func(rw http.ResponseWriter, _ *http.Request) {
		answer(rw, http.StatusOK, map[string]string{"message": "OK"})
	}
	mux.HandleFunc("GET /healthz", healthy)
	mux.HandleFunc("GET /readyz", healthy)
	return mux, nil
}

func (w *worker) allowed(rw http.ResponseWriter, r *http.Request) bool {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(token), []byte(w.token)) == 1 {
		return true
	}
	answer(rw, http.StatusUnauthorized, workState{Status: workFailed, Error: "the token is not the one of this worker"})
	return false
}

// start begins the work of a node. The same id again joins the work that runs or ended well, so an
// engine that restarted does not make a video twice.
func (w *worker) start(rw http.ResponseWriter, r *http.Request) {
	if !w.allowed(rw, r) {
		return
	}
	var request workRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, maxWorkBytes)).Decode(&request); err != nil {
		answer(rw, http.StatusBadRequest, workState{Status: workFailed, Error: "the request cannot be read: " + err.Error()})
		return
	}
	fn, known := functions[request.Function]
	if !known {
		answer(rw, http.StatusBadRequest, workState{Status: workFailed, Error: "this worker does not have the function " + request.Function + ": is it older than the engine?"})
		return
	}
	input, err := workflow.NewFunctionInputWith(request.Input)
	if err != nil {
		answer(rw, http.StatusBadRequest, workState{Status: workFailed, Error: err.Error()})
		return
	}
	w.respond(rw, r, w.begin(r.PathValue("id"), request.Function, fn, input))
}

func (w *worker) begin(id, name string, fn mediaFunc, input *workflow.FunctionInput) *remoteWork {
	w.mu.Lock()
	defer w.mu.Unlock()
	for old, work := range w.work {
		if !work.running() && time.Since(work.at) > keepResult {
			delete(w.work, old)
		}
	}
	if work, ok := w.work[id]; ok && (work.running() || work.state.Status == workDone) {
		return work
	}
	work := &remoteWork{ended: make(chan struct{})}
	w.work[id] = work
	go w.do(work, name, fn, input)
	return work
}

func (w *worker) do(work *remoteWork, name string, fn mediaFunc, input *workflow.FunctionInput) {
	begin := time.Now()
	state := workState{Status: workFailed, Error: "the function panicked"}
	defer func() {
		if r := recover(); r != nil {
			log.Error().Any("panic", r).Str("function", name).Msg("a media function panicked")
		}
		work.state, work.at = state, time.Now()
		close(work.ended)
		log.Info().Str("function", name).Str("status", state.Status).Dur("took", time.Since(begin)).Msg("media work ended")
	}()
	log.Info().Str("function", name).Msg("media work started")
	out, err := w.pkg.work(w.jobs, input, fn)
	if err != nil {
		state = workState{Status: workFailed, Error: err.Error()}
		return
	}
	state = workState{Status: workDone, Output: out}
}

func (w *worker) ask(rw http.ResponseWriter, r *http.Request) {
	if !w.allowed(rw, r) {
		return
	}
	w.mu.Lock()
	work, ok := w.work[r.PathValue("id")]
	w.mu.Unlock()
	if !ok {
		answer(rw, http.StatusNotFound, workState{Status: workUnknown})
		return
	}
	w.respond(rw, r, work)
}

// respond says how the work ended, or after a while that it still runs.
func (w *worker) respond(rw http.ResponseWriter, r *http.Request, work *remoteWork) {
	wait := time.NewTimer(answerWait)
	defer wait.Stop()
	select {
	case <-work.ended:
		answer(rw, http.StatusOK, work.state)
	case <-wait.C:
		answer(rw, http.StatusOK, workState{Status: workRunning})
	case <-r.Context().Done():
	}
}

func answer(rw http.ResponseWriter, status int, body any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(status)
	if err := json.NewEncoder(rw).Encode(body); err != nil {
		log.Debug().Err(err).Msg("the engine did not take the answer")
	}
}
