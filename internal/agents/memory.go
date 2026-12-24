package agents

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// MemoryStore is the in-memory Store. It loses everything on a restart, like every memory
// repository.
type MemoryStore struct {
	mu       sync.RWMutex
	sessions map[SessionKey]*memorySession
	shared   map[stateKey][]byte
	runs     map[RunKey]*memoryRun
	turns    []Turn // in the order they started
	memories map[MemoryKey][]Memory
}

type memorySession struct {
	session Session // without state
	events  []Event
}

type memoryRun struct {
	run   Run
	calls []ToolCall
	waits []Wait
}

// stateKey is where a state value lives: user and session are empty for wider scopes.
type stateKey struct {
	scope               StateScope
	app, user, id, name string
}

// compile-time assertion.
var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates a new in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		sessions: make(map[SessionKey]*memorySession),
		shared:   make(map[stateKey][]byte),
		runs:     make(map[RunKey]*memoryRun),
		memories: make(map[MemoryKey][]Memory),
	}
}

// CreateSession stores a session with its state.
func (r *MemoryStore) CreateSession(_ context.Context, s Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sessions[s.Key]; exists {
		return ErrSessionExists
	}
	r.setState(s.Key, s.State)
	s.State, s.LastSequence = nil, 0
	r.sessions[s.Key] = &memorySession{session: s}
	return nil
}

// FindSession returns a copy of a session with the state it shares.
func (r *MemoryStore) FindSession(_ context.Context, key SessionKey) (*Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	stored, ok := r.sessions[key]
	if !ok {
		return nil, ErrSessionNotFound
	}
	return r.withState(stored), nil
}

// ListSessions returns the sessions of an app or of one user.
func (r *MemoryStore) ListSessions(_ context.Context, app, user string) ([]*Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*Session, 0)
	for key, stored := range r.sessions {
		if key.App == app && (user == "" || key.User == user) {
			found = append(found, r.withState(stored))
		}
	}
	slices.SortFunc(found, func(a, b *Session) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), strings.Compare(a.Key.User, b.Key.User), strings.Compare(a.Key.ID, b.Key.ID))
	})
	return found, nil
}

// DeleteSession removes a session with its events and its own state.
func (r *MemoryStore) DeleteSession(_ context.Context, key SessionKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleteSession(key)
	return nil
}

// deleteSession removes a session. The caller holds the lock.
func (r *MemoryStore) deleteSession(key SessionKey) {
	delete(r.sessions, key)
	r.turns = slices.DeleteFunc(r.turns, func(t Turn) bool { return t.Conversation == key })
	for k := range r.shared {
		if k.scope == ScopeSession && k.app == key.App && k.user == key.User && k.id == key.ID {
			delete(r.shared, k)
		}
	}
}

// Events returns the events of a session, oldest first.
func (r *MemoryStore) Events(_ context.Context, key SessionKey, filter EventFilter) ([]Event, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	stored, ok := r.sessions[key]
	if !ok {
		return nil, nil
	}
	found := make([]Event, 0, len(stored.events))
	for _, e := range stored.events {
		if !e.OccurredAt.Before(filter.After) && e.Sequence > filter.AfterSequence {
			found = append(found, e)
		}
	}
	if filter.Last > 0 && len(found) > filter.Last {
		found = found[len(found)-filter.Last:]
	}
	return found, nil
}

// AppendEvent stores the next event of a session and changes state values.
func (r *MemoryStore) AppendEvent(_ context.Context, key SessionKey, e Event, state []StateValue) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.sessions[key]
	if !ok {
		return ErrSessionNotFound
	}
	if stored.session.LastSequence != e.Sequence-1 {
		return ErrConflict
	}
	stored.events = append(stored.events, e)
	stored.session.LastSequence = e.Sequence
	stored.session.UpdatedAt = e.OccurredAt
	r.setState(key, state)
	return nil
}

// StartRun stores a run, or returns the stored one.
func (r *MemoryStore) StartRun(_ context.Context, key RunKey, at time.Time) (*Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[key]
	if !ok {
		stored = &memoryRun{run: Run{Key: key, StartedAt: at}}
		r.runs[key] = stored
	}
	run := stored.run
	return &run, nil
}

// AddUsage adds tokens and working time to a run.
func (r *MemoryStore) AddUsage(_ context.Context, key RunKey, usage llm.Usage, worked time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[key]
	if !ok {
		return ErrRunNotFound
	}
	stored.run.Usage.Add(usage)
	stored.run.Worked += worked
	return nil
}

// StartCall stores a call as running.
func (r *MemoryStore) StartCall(_ context.Context, call ToolCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startCall(call)
}

// startCall stores a call. The caller holds the lock.
func (r *MemoryStore) startCall(call ToolCall) error {
	stored, ok := r.runs[call.Run]
	if !ok {
		return ErrRunNotFound
	}
	if stored.find(call) != nil {
		return ErrConflict
	}
	call.Status = CallRunning
	stored.calls = append(stored.calls, call)
	return nil
}

// StartWait stores a slow call with its wait.
func (r *MemoryStore) StartWait(_ context.Context, w Wait) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.startCall(w.Call); err != nil {
		return err
	}
	w.Call.Status = CallRunning
	stored := r.runs[w.Call.Run]
	stored.waits = append(stored.waits, w)
	return nil
}

// SetWaitState changes how far the engine got with a wait.
func (r *MemoryStore) SetWaitState(_ context.Context, execID workflow.ExecID, state WaitState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, run := range r.runs {
		for i := range run.waits {
			if run.waits[i].ExecID == execID {
				run.waits[i].State = state
			}
		}
	}
	return nil
}

// Waits returns the open waits of a run.
func (r *MemoryStore) Waits(_ context.Context, key RunKey) ([]Wait, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.runs[key]
	if !ok {
		return nil, nil
	}
	var open []Wait
	for _, w := range run.waits {
		if run.find(w.Call).Status == CallRunning {
			open = append(open, w)
		}
	}
	return open, nil
}

// FindWait returns the open wait with the given execution id.
func (r *MemoryStore) FindWait(_ context.Context, id workflow.ID, execID workflow.ExecID) (*Wait, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for key, run := range r.runs {
		for _, w := range run.waits {
			if key.WorkflowID == id && w.ExecID == execID && run.find(w.Call).Status == CallRunning {
				return &w, nil
			}
		}
	}
	return nil, ErrWaitNotFound
}

// FinishCall stores the outcome of a running call.
func (r *MemoryStore) FinishCall(_ context.Context, call ToolCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[call.Run]
	if !ok {
		return ErrRunNotFound
	}
	stored := run.find(call)
	if stored == nil || stored.Status != CallRunning {
		return ErrConflict
	}
	stored.Status, stored.FinishedAt, stored.Result, stored.Error = call.Status, call.FinishedAt, call.Result, call.Error
	return nil
}

// Calls returns the tool calls of a run in the order they started.
func (r *MemoryStore) Calls(_ context.Context, key RunKey) ([]ToolCall, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.runs[key]
	if !ok {
		return nil, nil
	}
	return slices.Clone(run.calls), nil
}

// find returns the stored call. The caller holds the lock.
func (r *memoryRun) find(call ToolCall) *ToolCall {
	for i := range r.calls {
		if r.calls[i].Turn == call.Turn && r.calls[i].CallID == call.CallID {
			return &r.calls[i]
		}
	}
	return nil
}

func (r *MemoryStore) setState(key SessionKey, state []StateValue) {
	for _, v := range state {
		r.shared[stateKeyOf(key, v)] = v.Value
	}
}

func stateKeyOf(key SessionKey, v StateValue) stateKey {
	k := stateKey{scope: v.Scope, app: key.App, name: v.Name}
	if v.Scope != ScopeApp {
		k.user = key.User
	}
	if v.Scope == ScopeSession {
		k.id = key.ID
	}
	return k
}

// withState copies a session and adds the state it sees. The caller holds the lock.
func (r *MemoryStore) withState(stored *memorySession) *Session {
	s := stored.session
	for k, value := range r.shared {
		v := StateValue{Scope: k.scope, Name: k.name, Value: value}
		if k == stateKeyOf(s.Key, v) {
			s.State = append(s.State, v)
		}
	}
	return &s
}
