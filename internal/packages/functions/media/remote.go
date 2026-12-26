package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxSends is how many times a node goes to a worker that forgets it.
	maxSends = 3
	// requestTimeout is for one request, with the time that a sleeping machine takes to wake up.
	requestTimeout = time.Minute
	maxStateBytes  = 4 << 20
)

var (
	// ErrWorkerURL is returned for a worker address that is not an http or https URL
	ErrWorkerURL = errors.New("MEDIA_WORKER_URL must be an http or https address")
	// ErrWorkerGone is returned when the worker stops answering
	ErrWorkerGone = errors.New("the media worker (MEDIA_WORKER_URL) does not answer")
	// ErrWorkerForgot is returned when the worker keeps losing the same work
	ErrWorkerForgot = errors.New("the media worker lost the work each time it was sent, which happens when its machine has too little memory")
	// ErrWorkerRefused is returned when the worker does not take the work
	ErrWorkerRefused = errors.New("the media worker refused the work")
)

// remoteWorker asks a worker on another machine for the work of a node.
type remoteWorker struct {
	base, token string
	client      *http.Client
	// patience is how long a worker may not answer before the node fails, and pause the time
	// between two questions.
	patience, pause time.Duration
}

// newRemoteWorker does not follow redirects, so the token only goes to the address in the settings.
func newRemoteWorker(address, token string) *remoteWorker {
	return &remoteWorker{
		base: strings.TrimRight(address, "/"), token: token, patience: 5 * time.Minute, pause: time.Second,
		client: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// work sends a node and asks about it until it ends. The time limit of the node counts in the worker.
func (r *remoteWorker) work(ctx context.Context, function string, info *workflow.ExecutionInfo) (map[string]any, error) {
	if u, err := url.Parse(r.base); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != schemeHTTPS) {
		return nil, ErrWorkerURL
	}
	body, err := json.Marshal(workRequest{Function: function, Input: info.Input.Raw()})
	if err != nil {
		return nil, err
	}
	address := r.base + workPath + workID(info, body)
	state, sent, answered := workState{Status: workUnknown}, 0, time.Now()
	for {
		var next workState
		if state.Status == workUnknown {
			if sent == maxSends {
				return nil, ErrWorkerForgot
			}
			next, err = r.request(ctx, http.MethodPut, address, body)
		} else {
			next, err = r.request(ctx, http.MethodGet, address, nil)
		}
		switch {
		case errors.Is(err, ErrWorkerGone):
			if time.Since(answered) > r.patience {
				return nil, err
			}
		case err != nil:
			return nil, err
		default:
			if state.Status == workUnknown {
				sent++
			}
			state, answered = next, time.Now()
		}
		switch state.Status {
		case workDone:
			return state.Output, nil
		case workFailed:
			return nil, errors.New(state.Error)
		}
		select {
		case <-time.After(r.pause):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// workID is the same when a step runs again with the same input, and then the worker goes on with
// the work it has.
func workID(info *workflow.ExecutionInfo, body []byte) string {
	if info.StepKey == "" {
		return uuid.NewString()
	}
	sum := sha256.Sum256(append([]byte(info.StepKey+"\n"), body...))
	return hex.EncodeToString(sum[:16])
}

// request returns ErrWorkerGone for a failure that may pass, such as a machine that is starting.
func (r *remoteWorker) request(ctx context.Context, method, address string, body []byte) (workState, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return workState{}, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "fuse-media")
	resp, err := r.client.Do(req)
	if ctx.Err() != nil {
		return workState{}, context.Cause(ctx)
	}
	if err != nil {
		return workState{}, fmt.Errorf("%w: %w", ErrWorkerGone, withoutURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStateBytes))
	if err != nil {
		return workState{}, fmt.Errorf("%w: %w", ErrWorkerGone, err)
	}
	var state workState
	readable := json.Unmarshal(data, &state) == nil && state.Status != ""
	switch {
	case resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests:
		return workState{}, fmt.Errorf("%w: it answered %d", ErrWorkerGone, resp.StatusCode)
	case readable && (resp.StatusCode == http.StatusOK || state.Status == workUnknown):
		return state, nil
	case readable:
		return workState{}, fmt.Errorf("%w: %s", ErrWorkerRefused, state.Error)
	default:
		return workState{}, fmt.Errorf("%w: something else answered %d at MEDIA_WORKER_URL", ErrWorkerRefused, resp.StatusCode)
	}
}
