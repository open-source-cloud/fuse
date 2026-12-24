package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newIdleTracker(t *testing.T) *activity.Tracker {
	t.Helper()
	tracker := activity.NewTracker(&config.Config{Idle: config.IdleConfig{After: time.Nanosecond, CheckInterval: time.Hour}})
	time.Sleep(time.Millisecond)
	require.True(t, tracker.SetIdle(true))
	return tracker
}

func TestActivityMiddleware_OnlyWritesWakeTheEngine(t *testing.T) {
	tests := []struct {
		method    string
		staysIdle bool
	}{
		{method: http.MethodGet, staysIdle: true},
		{method: http.MethodHead, staysIdle: true},
		{method: http.MethodPost},
		{method: http.MethodPut},
		{method: http.MethodDelete},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			tracker := newIdleTracker(t)
			served := false
			next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true })

			NewActivityMiddleware(tracker)(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tt.method, "/v1/schemas", nil))

			assert.True(t, served)
			assert.Equal(t, tt.staysIdle, tracker.Skip(time.Now()))
		})
	}
}

type countingPinger struct {
	pings int
	err   error
}

func (p *countingPinger) Ping(context.Context) error {
	p.pings++
	return p.err
}

func TestIdlePinger_Ping_SkipsTheDatabaseWhileIdle(t *testing.T) {
	db := &countingPinger{}
	tracker := newIdleTracker(t)
	pinger := NewIdlePinger(db, tracker)

	for range 3 {
		require.NoError(t, pinger.Ping(t.Context()))
	}
	assert.Equal(t, 1, db.pings, "the first ping has nothing to reuse")

	tracker.Touch()
	require.NoError(t, pinger.Ping(t.Context()))
	assert.Equal(t, 2, db.pings, "an awake engine always asks the database")
}

func TestIdlePinger_Ping_NeverReusesAFailure(t *testing.T) {
	db := &countingPinger{err: errors.New("down")}
	pinger := NewIdlePinger(db, newIdleTracker(t))

	require.Error(t, pinger.Ping(t.Context()))
	db.err = nil

	require.NoError(t, pinger.Ping(t.Context()))
	assert.Equal(t, 2, db.pings)
}
