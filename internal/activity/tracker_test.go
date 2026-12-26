package activity

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/stretchr/testify/assert"
)

func newTestTracker(cfg config.IdleConfig) (*Tracker, func(time.Duration)) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tracker := newTracker(cfg, func() time.Time { return now })
	return tracker, func(d time.Duration) { now = now.Add(d) }
}

var testIdle = config.IdleConfig{After: 5 * time.Minute, CheckInterval: time.Hour}

func TestTracker_SetIdle_NeedsAQuietEngine(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.IdleConfig
		act  func(*Tracker, func(time.Duration))
		want bool
	}{
		{name: "just started", cfg: testIdle, act: func(_ *Tracker, _ func(time.Duration)) {}},
		{name: "nothing for the whole window", cfg: testIdle, want: true,
			act: func(_ *Tracker, pass func(time.Duration)) { pass(5 * time.Minute) }},
		{name: "recent activity", cfg: testIdle,
			act: func(tr *Tracker, pass func(time.Duration)) { pass(5 * time.Minute); tr.Touch() }},
		{name: "a workflow waits for hours", cfg: testIdle,
			act: func(tr *Tracker, pass func(time.Duration)) { tr.WorkflowStarted(); pass(3 * time.Hour) }},
		{name: "the workflow ended a while ago", cfg: testIdle, want: true,
			act: func(tr *Tracker, pass func(time.Duration)) {
				tr.WorkflowStarted()
				tr.WorkflowStopped()
				pass(5 * time.Minute)
			}},
		{name: "idling is off", cfg: config.IdleConfig{CheckInterval: time.Hour},
			act: func(_ *Tracker, pass func(time.Duration)) { pass(24 * time.Hour) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker, pass := newTestTracker(tt.cfg)
			tt.act(tracker, pass)

			changed := tracker.SetIdle(true)

			assert.Equal(t, tt.want, changed)
			assert.Equal(t, tt.want, tracker.Skip(tracker.now()))
		})
	}
}

func TestTracker_Skip_OnlyBetweenIdleChecks(t *testing.T) {
	tracker, pass := newTestTracker(testIdle)
	last := tracker.now()
	pass(10 * time.Minute)
	assert.False(t, tracker.Skip(last), "an awake engine skips nothing")

	tracker.SetIdle(true)
	assert.True(t, tracker.Skip(last))
	pass(time.Hour)
	assert.False(t, tracker.Skip(last), "the idle check is due")

	tracker.Touch()
	assert.False(t, tracker.Skip(tracker.now()), "activity wakes the engine")
}

func TestTracker_HeartbeatOlderThan(t *testing.T) {
	tracker, pass := newTestTracker(testIdle)
	assert.True(t, tracker.HeartbeatOlderThan(time.Second), "never sent")

	tracker.HeartbeatSent()
	assert.False(t, tracker.HeartbeatOlderThan(time.Second))
	pass(time.Second)
	assert.True(t, tracker.HeartbeatOlderThan(time.Second))
}

func TestTracker_DatabaseAwake(t *testing.T) {
	tracker, pass := newTestTracker(testIdle)
	assert.True(t, tracker.DatabaseAwake(time.Minute), "the engine is awake")

	pass(5 * time.Minute)
	tracker.SetIdle(true)
	assert.False(t, tracker.DatabaseAwake(time.Minute))

	tracker.HeartbeatSent()
	assert.True(t, tracker.DatabaseAwake(time.Minute), "an idle check just happened")
	pass(time.Minute)
	assert.False(t, tracker.DatabaseAwake(time.Minute))
}

func TestTracker_Silences(t *testing.T) {
	tracker, pass := newTestTracker(testIdle)
	tracker.silence = 15 * time.Second
	tracker.HeartbeatSent()
	before := tracker.Silences()

	pass(14 * time.Second)
	tracker.HeartbeatSent()
	assert.Equal(t, before, tracker.Silences(), "in time")

	pass(15 * time.Second)
	assert.Equal(t, before, tracker.Silences(), "only a heartbeat ends a silence")
	tracker.HeartbeatSent()
	assert.Equal(t, before+1, tracker.Silences())
}
