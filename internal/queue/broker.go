package queue

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"
)

// Pause between two attempts at the same message, for the brokers that cannot put one back.
const (
	firstRetryPause   = time.Second
	longestRetryPause = 30 * time.Second
)

// connectTimeout bounds the first connection to a broker.
const connectTimeout = 10 * time.Second

// errInlineCredentials is returned for a broker address that carries a user or password, which
// would be saved in the schema.
var errInlineCredentials = errors.New("put the user and password in a credential, not in the endpoint")

func rejectUserInfo(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		// The error of url.Parse repeats the address, which may hold a password.
		return errors.New("the endpoint is not a valid address")
	}
	if u.User != nil {
		return errInlineCredentials
	}
	return nil
}

// handleUntilDone calls h until it accepts the message, pausing longer each time. It returns an
// error only when ctx ends first.
func handleUntilDone(ctx context.Context, h Handler, msg Message, logf func(string, ...any)) error {
	for pause := firstRetryPause; ; pause = min(pause*2, longestRetryPause) {
		err := h(ctx, msg)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		logf("message %s failed, trying again in %s: %v", msg.ID, pause, err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// limiter runs functions in goroutines, at most n at once.
type limiter struct {
	slots chan struct{}
	wg    sync.WaitGroup
}

func newLimiter(n int) *limiter { return &limiter{slots: make(chan struct{}, n)} }

func (l *limiter) run(f func()) {
	l.slots <- struct{}{}
	l.wg.Go(func() {
		defer func() { <-l.slots }()
		f()
	})
}

func (l *limiter) wait() { l.wg.Wait() }

func requireFields(driver string, fields map[string]string) error {
	for _, name := range []string{"endpoint", "queue", "subscription"} {
		if value, needed := fields[name]; needed && value == "" {
			return fmt.Errorf("%s: %s is required", driver, name)
		}
	}
	return nil
}
