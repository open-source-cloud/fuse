package handlers

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"github.com/open-source-cloud/fuse/internal/activity"
)

// NewActivityMiddleware wakes an idle engine on every request that can change something. Reads,
// such as health probes, leave it idle (ADR-0051).
func NewActivityMiddleware(tracker *activity.Tracker) mux.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
			default:
				tracker.Touch()
			}
			next.ServeHTTP(w, r)
		})
	}
}

// IdlePinger answers from the last good ping while the engine is idle, so readiness probes do not
// keep the database awake. A failed ping is never reused.
type IdlePinger struct {
	db      DatabasePinger
	tracker *activity.Tracker

	mu     sync.Mutex
	lastOK time.Time
}

// NewIdlePinger wraps db for the readiness probe.
func NewIdlePinger(db DatabasePinger, tracker *activity.Tracker) *IdlePinger {
	return &IdlePinger{db: db, tracker: tracker}
}

// Ping implements DatabasePinger.
func (p *IdlePinger) Ping(ctx context.Context) error {
	p.mu.Lock()
	lastOK := p.lastOK
	p.mu.Unlock()
	if p.tracker.Skip(lastOK) {
		return nil
	}

	err := p.db.Ping(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.lastOK = time.Time{}
		return err
	}
	p.lastOK = time.Now()
	return nil
}
