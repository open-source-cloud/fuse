package repositories

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
)

// MemoryAgentRepository is the in-memory AgentRepository. It loses everything on a restart, like
// every memory repository.
type MemoryAgentRepository struct {
	mu       sync.RWMutex
	sessions map[agents.SessionKey]*memoryAgentSession
	shared   map[agentStateKey][]byte
	runs     map[agents.RunKey]*memoryAgentRun
}

type memoryAgentSession struct {
	session agents.Session // without state
	events  []agents.Event
}

type memoryAgentRun struct {
	run   agents.Run
	calls []agents.ToolCall
}

// agentStateKey is where a state value lives: user and session are empty for wider scopes.
type agentStateKey struct {
	scope               agents.StateScope
	app, user, id, name string
}

// compile-time assertion.
var _ AgentRepository = (*MemoryAgentRepository)(nil)

// NewMemoryAgentRepository creates a new in-memory AgentRepository.
func NewMemoryAgentRepository() *MemoryAgentRepository {
	return &MemoryAgentRepository{
		sessions: make(map[agents.SessionKey]*memoryAgentSession),
		shared:   make(map[agentStateKey][]byte),
		runs:     make(map[agents.RunKey]*memoryAgentRun),
	}
}

// CreateSession stores a session with its state.
func (r *MemoryAgentRepository) CreateSession(_ context.Context, s agents.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sessions[s.Key]; exists {
		return agents.ErrSessionExists
	}
	r.setState(s.Key, s.State)
	s.State, s.LastSequence = nil, 0
	r.sessions[s.Key] = &memoryAgentSession{session: s}
	return nil
}

// FindSession returns a copy of a session with the state it shares.
func (r *MemoryAgentRepository) FindSession(_ context.Context, key agents.SessionKey) (*agents.Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	stored, ok := r.sessions[key]
	if !ok {
		return nil, agents.ErrSessionNotFound
	}
	return r.withState(stored), nil
}

// ListSessions returns the sessions of an app or of one user.
func (r *MemoryAgentRepository) ListSessions(_ context.Context, app, user string) ([]*agents.Session, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]*agents.Session, 0)
	for key, stored := range r.sessions {
		if key.App == app && (user == "" || key.User == user) {
			found = append(found, r.withState(stored))
		}
	}
	slices.SortFunc(found, func(a, b *agents.Session) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), strings.Compare(a.Key.User, b.Key.User), strings.Compare(a.Key.ID, b.Key.ID))
	})
	return found, nil
}

// DeleteSession removes a session with its events and its own state.
func (r *MemoryAgentRepository) DeleteSession(_ context.Context, key agents.SessionKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, key)
	for k := range r.shared {
		if k.scope == agents.ScopeSession && k.app == key.App && k.user == key.User && k.id == key.ID {
			delete(r.shared, k)
		}
	}
	return nil
}

// Events returns the events of a session, oldest first.
func (r *MemoryAgentRepository) Events(_ context.Context, key agents.SessionKey, filter agents.EventFilter) ([]agents.Event, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	stored, ok := r.sessions[key]
	if !ok {
		return nil, nil
	}
	found := make([]agents.Event, 0, len(stored.events))
	for _, e := range stored.events {
		if !e.OccurredAt.Before(filter.After) {
			found = append(found, e)
		}
	}
	if filter.Last > 0 && len(found) > filter.Last {
		found = found[len(found)-filter.Last:]
	}
	return found, nil
}

// AppendEvent stores the next event of a session and changes state values.
func (r *MemoryAgentRepository) AppendEvent(_ context.Context, key agents.SessionKey, e agents.Event, state []agents.StateValue) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.sessions[key]
	if !ok {
		return agents.ErrSessionNotFound
	}
	if stored.session.LastSequence != e.Sequence-1 {
		return agents.ErrConflict
	}
	stored.events = append(stored.events, e)
	stored.session.LastSequence = e.Sequence
	stored.session.UpdatedAt = e.OccurredAt
	r.setState(key, state)
	return nil
}

// StartRun stores a run, or returns the stored one.
func (r *MemoryAgentRepository) StartRun(_ context.Context, key agents.RunKey, at time.Time) (*agents.Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[key]
	if !ok {
		stored = &memoryAgentRun{run: agents.Run{Key: key, StartedAt: at}}
		r.runs[key] = stored
	}
	run := stored.run
	return &run, nil
}

// AddUsage adds tokens and working time to a run.
func (r *MemoryAgentRepository) AddUsage(_ context.Context, key agents.RunKey, usage llm.Usage, worked time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[key]
	if !ok {
		return agents.ErrRunNotFound
	}
	stored.run.Usage.Add(usage)
	stored.run.Worked += worked
	return nil
}

// StartCall stores a call as running.
func (r *MemoryAgentRepository) StartCall(_ context.Context, call agents.ToolCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored, ok := r.runs[call.Run]
	if !ok {
		return agents.ErrRunNotFound
	}
	if stored.find(call) != nil {
		return agents.ErrConflict
	}
	call.Status = agents.CallRunning
	stored.calls = append(stored.calls, call)
	return nil
}

// FinishCall stores the outcome of a running call.
func (r *MemoryAgentRepository) FinishCall(_ context.Context, call agents.ToolCall) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[call.Run]
	if !ok {
		return agents.ErrRunNotFound
	}
	stored := run.find(call)
	if stored == nil || stored.Status != agents.CallRunning {
		return agents.ErrConflict
	}
	stored.Status, stored.FinishedAt, stored.Result, stored.Error = call.Status, call.FinishedAt, call.Result, call.Error
	return nil
}

// Calls returns the tool calls of a run in the order they started.
func (r *MemoryAgentRepository) Calls(_ context.Context, key agents.RunKey) ([]agents.ToolCall, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	run, ok := r.runs[key]
	if !ok {
		return nil, nil
	}
	return slices.Clone(run.calls), nil
}

// find returns the stored call. The caller holds the lock.
func (r *memoryAgentRun) find(call agents.ToolCall) *agents.ToolCall {
	for i := range r.calls {
		if r.calls[i].Turn == call.Turn && r.calls[i].CallID == call.CallID {
			return &r.calls[i]
		}
	}
	return nil
}

func (r *MemoryAgentRepository) setState(key agents.SessionKey, state []agents.StateValue) {
	for _, v := range state {
		r.shared[stateKeyOf(key, v)] = v.Value
	}
}

func stateKeyOf(key agents.SessionKey, v agents.StateValue) agentStateKey {
	k := agentStateKey{scope: v.Scope, app: key.App, name: v.Name}
	if v.Scope != agents.ScopeApp {
		k.user = key.User
	}
	if v.Scope == agents.ScopeSession {
		k.id = key.ID
	}
	return k
}

// withState copies a session and adds the state it sees. The caller holds the lock.
func (r *MemoryAgentRepository) withState(stored *memoryAgentSession) *agents.Session {
	s := stored.session
	for k, value := range r.shared {
		v := agents.StateValue{Scope: k.scope, Name: k.name, Value: value}
		if k == stateKeyOf(s.Key, v) {
			s.State = append(s.State, v)
		}
	}
	return &s
}
