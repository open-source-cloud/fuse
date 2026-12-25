// Package runwait lets a caller wait for a workflow execution, whichever replica runs it (ADR-0082).
package runwait

import (
	"context"
	"sync"
	"time"
)

const (
	firstPause   = 50 * time.Millisecond
	slowestPause = time.Second
)

// Hub tells the callers that wait on this replica that an execution changed. It only makes the
// answer faster: whoever waits also reads the database, which is how it learns about an execution
// that another replica runs. A nil Hub does nothing.
type Hub struct {
	mu      sync.Mutex
	waiting map[string]map[chan struct{}]struct{}
}

// NewHub returns an empty Hub.
func NewHub() *Hub {
	return &Hub{waiting: make(map[string]map[chan struct{}]struct{})}
}

// Changed says that the stored state of an execution changed. It never blocks.
func (h *Hub) Changed(workflowID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for wake := range h.waiting[workflowID] {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) subscribe(workflowID string) (wake chan struct{}, stop func()) {
	if h == nil {
		return nil, func() {}
	}
	// One place in the channel keeps a change that comes while the caller reads the state.
	wake = make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting[workflowID] == nil {
		h.waiting[workflowID] = make(map[chan struct{}]struct{})
	}
	h.waiting[workflowID][wake] = struct{}{}
	return wake, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.waiting[workflowID], wake)
		if len(h.waiting[workflowID]) == 0 {
			delete(h.waiting, workflowID)
		}
	}
}

// Poll calls read until it says it is done or the wait is over, and returns what the last call
// returned. It reads at least once, again whenever the Hub reports a change, and otherwise less and
// less often, down to once a second.
func Poll[T any](ctx context.Context, hub *Hub, workflowID string, wait time.Duration, read func() (value T, done bool, err error)) (T, error) {
	wake, stop := hub.subscribe(workflowID)
	defer stop()
	deadline := time.Now().Add(wait)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for pause := firstPause; ; pause = min(pause*3/2, slowestPause) {
		last := !time.Now().Before(deadline)
		value, done, err := read()
		if done || last {
			return value, err
		}
		timer.Reset(min(pause, max(time.Until(deadline), 0)))
		select {
		case <-ctx.Done():
			return value, ctx.Err()
		case <-wake:
		case <-timer.C:
		}
	}
}
