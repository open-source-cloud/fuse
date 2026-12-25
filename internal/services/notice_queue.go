package services

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	// noticeLease is how long a node has to send a notice before another one may take it over.
	noticeLease = 5 * time.Minute
	// noticeSweepInterval is how often notices left behind by a stopped node are looked for.
	noticeSweepInterval = 5 * time.Minute
)

type (
	// dueNotice is a stored notice and when it may be sent.
	dueNotice[K comparable] struct {
		key K
		at  time.Time
	}

	// noticeQueue sends stored notices in the background, attempt after attempt, and picks up the ones
	// a stopped node left behind. The storage decides which node sends: see the Claim of each
	// repository.
	noticeQueue[K comparable] struct {
		name string
		// pending returns the stored notices that still have to be sent.
		pending func() ([]dueNotice[K], error)
		// attempt sends a notice once. It returns when to try again, if at all.
		attempt func(key K) (time.Time, bool)
		// skip reports whether the search for abandoned notices can wait, as on an idle engine (ADR-0051).
		skip  func(last time.Time) bool
		slots chan struct{} // caps the notices sent at the same time

		mu      sync.Mutex
		stopped bool
		active  map[K]struct{} // being handled by this node
		running sync.WaitGroup
		stop    chan struct{}
	}
)

func newNoticeQueue[K comparable](name string, slots int, skip func(last time.Time) bool) *noticeQueue[K] {
	return &noticeQueue[K]{
		name: name, skip: skip,
		slots: make(chan struct{}, slots), active: make(map[K]struct{}), stop: make(chan struct{}),
	}
}

// Start looks for notices that a stopped engine left behind, now and from time to time.
func (q *noticeQueue[K]) Start() {
	q.spawn(func() {
		for {
			last := time.Now()
			q.sweep()
			for {
				if !q.wait(noticeSweepInterval) {
					return
				}
				if q.skip == nil || !q.skip(last) {
					break
				}
			}
		}
	})
}

// Stop waits for the notices being sent. One that waits for its next attempt stays stored, and is
// sent by another node or after the restart.
func (q *noticeQueue[K]) Stop(ctx context.Context) error {
	q.mu.Lock()
	if !q.stopped {
		q.stopped = true
		close(q.stop)
	}
	q.mu.Unlock()

	done := make(chan struct{})
	go func() {
		q.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s notices still being sent: %w", q.name, ctx.Err())
	}
}

func (q *noticeQueue[K]) sweep() {
	pending, err := q.pending()
	if err != nil {
		log.Error().Err(err).Msgf("failed to look for pending %s notices", q.name)
		return
	}
	for _, p := range pending {
		q.handle(p)
	}
}

// spawn runs fn in the background, unless the engine is stopping.
func (q *noticeQueue[K]) spawn(fn func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return
	}
	q.running.Go(fn)
}

// wait sleeps for d. It returns false when the engine is stopping.
func (q *noticeQueue[K]) wait(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-q.stop:
		return false
	}
}

// handle sends one notice in the background, attempt after attempt, unless this node already does.
func (q *noticeQueue[K]) handle(p dueNotice[K]) {
	q.mu.Lock()
	_, busy := q.active[p.key]
	if !busy && !q.stopped {
		q.active[p.key] = struct{}{}
	}
	q.mu.Unlock()
	if busy {
		return
	}
	q.spawn(func() {
		defer func() {
			q.mu.Lock()
			delete(q.active, p.key)
			q.mu.Unlock()
		}()
		next := p.at
		for again := true; again; {
			if !q.wait(max(time.Until(next), 0)) {
				return
			}
			next, again = q.attemptInSlot(p.key)
		}
	})
}

func (q *noticeQueue[K]) attemptInSlot(key K) (time.Time, bool) {
	select {
	case q.slots <- struct{}{}:
		defer func() { <-q.slots }()
	case <-q.stop:
		return time.Time{}, false
	}
	return q.attempt(key)
}
