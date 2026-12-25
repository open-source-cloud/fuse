// Package activity tracks whether the engine has work, so the parts that poll the database can
// stop while it has none (ADR-0051).
package activity

import (
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
)

// Tracker knows how many workflows run on this node and when something last happened. The engine
// turns idle only when SetIdle says so, and wakes on the next activity.
type Tracker struct {
	mu            sync.Mutex
	idleAfter     time.Duration
	checkInterval time.Duration
	now           func() time.Time

	running       int
	lastActivity  time.Time
	lastHeartbeat time.Time
	idle          bool

	// silence is how long this node can go without a heartbeat before the others may take it for dead.
	silence  time.Duration
	silences int
	stopping bool

	unreadable map[string]struct{}
}

// NewTracker creates a Tracker for an engine that has just started.
func NewTracker(cfg *config.Config) *Tracker {
	t := newTracker(cfg.Idle, time.Now)
	t.silence = cfg.HA.LeaseTimeout / 2
	return t
}

func newTracker(cfg config.IdleConfig, now func() time.Time) *Tracker {
	return &Tracker{
		idleAfter:     cfg.After,
		checkInterval: cfg.CheckInterval,
		now:           now,
		lastActivity:  now(),
		unreadable:    make(map[string]struct{}),
	}
}

// Touch records activity and wakes an idle engine.
func (t *Tracker) Touch() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.touch()
}

func (t *Tracker) touch() {
	t.lastActivity = t.now()
	t.idle = false
}

// WorkflowStarted counts a workflow that runs, sleeps or waits on this node.
func (t *Tracker) WorkflowStarted() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running++
	t.touch()
}

// WorkflowStopped undoes one WorkflowStarted.
func (t *Tracker) WorkflowStopped() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running--
	t.touch()
}

// Running returns how many workflows this node runs.
func (t *Tracker) Running() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

// SetUnreadable records whether this node could not start a workflow because its history is gone from
// the object store. Such a workflow does not run, and the only thing left to do is to cancel it.
func (t *Tracker) SetUnreadable(workflowID string, unreadable bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if unreadable {
		t.unreadable[workflowID] = struct{}{}
		return
	}
	delete(t.unreadable, workflowID)
}

// Unreadable reports whether SetUnreadable was called for the workflow.
func (t *Tracker) Unreadable(workflowID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, found := t.unreadable[workflowID]
	return found
}

// HasUnreadable reports whether SetUnreadable was called for any workflow.
func (t *Tracker) HasUnreadable() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.unreadable) > 0
}

// Quiet reports whether this node runs nothing and nothing happened for IDLE_AFTER, so it could
// turn idle. It is always false when idling is off.
func (t *Tracker) Quiet() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.quiet()
}

func (t *Tracker) quiet() bool {
	return t.idleAfter > 0 && t.checkInterval > 0 &&
		t.running == 0 && t.now().Sub(t.lastActivity) >= t.idleAfter
}

// SetIdle turns the engine idle or wakes it, and reports whether that changed anything. It stays
// awake when something happened since the caller looked at Quiet.
func (t *Tracker) SetIdle(idle bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	idle = idle && t.quiet()
	changed := t.idle != idle
	t.idle = idle
	return changed
}

// Skip reports whether periodic work last done at the given time can wait: the engine is idle and
// IDLE_CHECK_INTERVAL has not passed yet.
func (t *Tracker) Skip(last time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.idle && t.now().Sub(last) < t.checkInterval
}

// DatabaseAwake reports whether background work can use the database without waking it: the engine
// is not idle, or its last heartbeat, which goes with every idle check, is younger than window.
func (t *Tracker) DatabaseAwake(window time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.idle || t.now().Sub(t.lastHeartbeat) < window
}

// HeartbeatSent records that this node just told the others it is alive.
func (t *Tracker) HeartbeatSent() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.silence > 0 && now.Sub(t.lastHeartbeat) >= t.silence {
		t.silences++
	}
	t.lastHeartbeat = now
}

// Silences counts the heartbeats that came so late that other nodes may have taken this one for dead,
// and claimed its workflows. While the count stays the same, a claim still holds.
func (t *Tracker) Silences() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.silences
}

// Stop records that the engine is about to stop, so nothing waits for the storage any longer.
func (t *Tracker) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopping = true
}

// Stopping reports whether Stop was called.
func (t *Tracker) Stopping() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopping
}

// HeartbeatOlderThan reports whether the last heartbeat is at least that old, or was never sent.
func (t *Tracker) HeartbeatOlderThan(age time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.now().Sub(t.lastHeartbeat) >= age
}
