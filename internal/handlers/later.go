package handlers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/open-source-cloud/fuse/internal/dtos"
)

type laterKey struct{}

// laterSlot holds the rest of a reply. It is closed once the request left the actor, so a worker that
// comes too late cannot write to it.
type laterSlot struct {
	mu     sync.Mutex
	reply  http.HandlerFunc
	closed bool
}

func (s *laterSlot) close() http.HandlerFunc {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.reply
}

// NewLaterMiddleware lets a handler of an actor pool leave the reply for after the actor is done
// with the request. A pool has few workers, so one that waited for a workflow would keep other
// requests from being served.
func NewLaterMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slot := &laterSlot{}
		r = r.WithContext(context.WithValue(r.Context(), laterKey{}, slot))
		next.ServeHTTP(w, r)
		if reply := slot.close(); reply != nil {
			reply(w, r)
		}
	})
}

// replyLater runs reply in the goroutine of the request once the actor is done with it. The actor
// must not write to the response. Without the middleware, as in a unit test, it runs at once.
func replyLater(w http.ResponseWriter, r *http.Request, reply http.HandlerFunc) {
	slot, ok := r.Context().Value(laterKey{}).(*laterSlot)
	if !ok {
		reply(w, r)
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if !slot.closed {
		slot.reply = reply
	}
}

// NewBodyLimitMiddleware reads the body before the request reaches an actor, so a slow sender does
// not hold a worker, and refuses one over limit bytes.
func NewBodyLimitMiddleware(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
			var tooLarge *http.MaxBytesError
			switch {
			case errors.As(err, &tooLarge):
				_ = writeJSON(w, http.StatusRequestEntityTooLarge, tooLargeError(limit))
				return
			case err != nil:
				_ = writeJSON(w, http.StatusBadRequest, dtos.ErrorResponse{Message: "failed to read request body", Code: BadRequest, Fields: EmptyFields})
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
		})
	}
}
