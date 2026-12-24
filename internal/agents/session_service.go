package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/platform"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/toolauth"
)

// SessionService is adk-go's session service on a SessionStore. adk-go ships one for SQL databases,
// but it brings a second database layer and keeps state in JSON columns.
type SessionService struct {
	store SessionStore
}

var _ session.Service = (*SessionService)(nil)

// NewSessionService creates a session service on a store.
func NewSessionService(store SessionStore) *SessionService {
	return &SessionService{store: store}
}

// Create stores a new session.
func (s *SessionService) Create(ctx context.Context, req *session.CreateRequest) (*session.CreateResponse, error) {
	if req.AppName == "" || req.UserID == "" {
		return nil, fmt.Errorf("app name and user id are required, got %q and %q", req.AppName, req.UserID)
	}
	key := SessionKey{App: req.AppName, User: req.UserID, ID: req.SessionID}
	if key.ID == "" {
		key.ID = platform.NewUUID(ctx)
	}
	state, err := encodeState(req.State)
	if err != nil {
		return nil, err
	}
	if err := s.store.CreateSession(ctx, Session{Key: key, UpdatedAt: storedTime(platform.Now(ctx)), State: state}); err != nil {
		return nil, fmt.Errorf("create session %s: %w", key.ID, err)
	}
	// Read it back for the values the session shares with its app and user.
	live, err := s.load(ctx, key)
	if err != nil {
		return nil, err
	}
	return &session.CreateResponse{Session: live}, nil
}

// Get returns a session with its events.
func (s *SessionService) Get(ctx context.Context, req *session.GetRequest) (*session.GetResponse, error) {
	if req.AppName == "" || req.UserID == "" || req.SessionID == "" {
		return nil, fmt.Errorf("app name, user id and session id are required, got %q, %q and %q", req.AppName, req.UserID, req.SessionID)
	}
	key := SessionKey{App: req.AppName, User: req.UserID, ID: req.SessionID}
	live, err := s.load(ctx, key)
	if err != nil {
		return nil, err
	}
	if req.ExcludeEvents {
		return &session.GetResponse{Session: live}, nil
	}
	stored, err := s.store.Events(ctx, key, EventFilter{After: req.After, Last: req.NumRecentEvents})
	if err != nil {
		return nil, fmt.Errorf("load events of session %s: %w", key.ID, err)
	}
	for _, e := range stored {
		event := &session.Event{}
		if err := json.Unmarshal(e.Payload, event); err != nil {
			return nil, fmt.Errorf("decode event %d of session %s: %w", e.Sequence, key.ID, err)
		}
		live.events = append(live.events, event)
		// An event added after the session was read is part of what the caller sees, so the next
		// append comes after it.
		live.lastSequence = max(live.lastSequence, e.Sequence)
	}
	return &session.GetResponse{Session: live}, nil
}

// List returns the sessions of an app or of one of its users, without events.
func (s *SessionService) List(ctx context.Context, req *session.ListRequest) (*session.ListResponse, error) {
	if req.AppName == "" {
		return nil, errors.New("app name is required")
	}
	stored, err := s.store.ListSessions(ctx, req.AppName, req.UserID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	sessions := make([]session.Session, 0, len(stored))
	for _, rec := range stored {
		live, err := newLiveSession(rec)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, live)
	}
	return &session.ListResponse{Sessions: sessions}, nil
}

// Delete removes a session.
func (s *SessionService) Delete(ctx context.Context, req *session.DeleteRequest) error {
	if req.AppName == "" || req.UserID == "" || req.SessionID == "" {
		return fmt.Errorf("app name, user id and session id are required, got %q, %q and %q", req.AppName, req.UserID, req.SessionID)
	}
	return s.store.DeleteSession(ctx, SessionKey{App: req.AppName, User: req.UserID, ID: req.SessionID})
}

// AppendEvent stores an event and applies its state changes. It fails with ErrConflict when someone
// else added an event since the session was read.
func (s *SessionService) AppendEvent(ctx context.Context, current session.Session, event *session.Event) error {
	if current == nil || event == nil {
		return errors.New("session and event are required")
	}
	if event.Partial {
		return nil
	}
	live, ok := current.(*liveSession)
	if !ok {
		return fmt.Errorf("unexpected session type %T", current)
	}
	if err := checkAuthConfigs(event.Actions.RequestedAuthConfigs); err != nil {
		return err
	}
	if event.ID == "" {
		event.ID = platform.NewUUID(ctx)
	}
	event.Timestamp = storedTime(event.Timestamp)

	live.appending.Lock()
	defer live.appending.Unlock()
	kept := withoutTempState(event)
	state, err := encodeState(kept.Actions.StateDelta)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(kept)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	occurredAt := event.Timestamp
	if occurredAt.IsZero() { // an event built by hand; not every database can store year 1
		occurredAt = storedTime(platform.Now(ctx))
	}
	if err := s.store.AppendEvent(ctx, live.key, Event{
		Sequence:     live.lastSequence + 1,
		ID:           event.ID,
		InvocationID: event.InvocationID,
		Author:       event.Author,
		OccurredAt:   occurredAt,
		Payload:      payload,
	}, state); err != nil {
		return fmt.Errorf("append event to session %s: %w", live.key.ID, asADK(err))
	}
	live.add(event, kept)
	return nil
}

func (s *SessionService) load(ctx context.Context, key SessionKey) (*liveSession, error) {
	stored, err := s.store.FindSession(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("load session %s: %w", key.ID, asADK(err))
	}
	return newLiveSession(stored)
}

// asADK adds adk-go's own error to a missing session, which its callers check for.
func asADK(err error) error {
	if errors.Is(err, ErrSessionNotFound) {
		return errors.Join(session.ErrNotFound, err)
	}
	return err
}

// storedTime cuts a time to what the databases keep, so an event reads back as it was written.
func storedTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

// checkAuthConfigs refuses an event with a credential request that could not be read back.
func checkAuthConfigs(configs map[string]toolauth.Config) error {
	if len(configs) == 0 {
		return nil
	}
	b, err := json.Marshal(configs)
	if err != nil {
		return fmt.Errorf("encode requested auth configs: %w", err)
	}
	var decoded map[string]toolauth.Config
	if err := json.Unmarshal(b, &decoded); err != nil {
		return fmt.Errorf("requested auth configs do not decode: %w", err)
	}
	return nil
}

// withoutTempState returns the event without the state that lives only as long as the invocation.
func withoutTempState(event *session.Event) *session.Event {
	kept := *event
	kept.Actions.StateDelta = maps.Clone(event.Actions.StateDelta)
	maps.DeleteFunc(kept.Actions.StateDelta, func(name string, _ any) bool {
		return strings.HasPrefix(name, session.KeyPrefixTemp)
	})
	return &kept
}

// encodeState turns adk-go's prefixed names into scoped values.
func encodeState(state map[string]any) ([]StateValue, error) {
	values := make([]StateValue, 0, len(state))
	for _, name := range slices.Sorted(maps.Keys(state)) {
		if strings.HasPrefix(name, session.KeyPrefixTemp) {
			continue
		}
		b, err := json.Marshal(state[name])
		if err != nil {
			return nil, fmt.Errorf("encode state %q: %w", name, err)
		}
		v := StateValue{Scope: ScopeSession, Name: name, Value: b}
		if rest, ok := strings.CutPrefix(name, session.KeyPrefixApp); ok {
			v.Scope, v.Name = ScopeApp, rest
		} else if rest, ok := strings.CutPrefix(name, session.KeyPrefixUser); ok {
			v.Scope, v.Name = ScopeUser, rest
		}
		values = append(values, v)
	}
	return values, nil
}

// liveSession is a session as adk-go works with it.
type liveSession struct {
	key SessionKey

	// appending keeps the appends of one invocation in order.
	appending    sync.Mutex
	lastSequence int64

	mu        sync.RWMutex
	state     map[string]any
	events    []*session.Event
	updatedAt time.Time
}

func newLiveSession(stored *Session) (*liveSession, error) {
	live := &liveSession{
		key:          stored.Key,
		lastSequence: stored.LastSequence,
		state:        make(map[string]any, len(stored.State)),
		updatedAt:    stored.UpdatedAt,
	}
	for _, v := range stored.State {
		var value any
		if err := json.Unmarshal(v.Value, &value); err != nil {
			return nil, fmt.Errorf("decode state %q of session %s: %w", v.Name, stored.Key.ID, err)
		}
		name := v.Name
		switch v.Scope {
		case ScopeApp:
			name = session.KeyPrefixApp + name
		case ScopeUser:
			name = session.KeyPrefixUser + name
		case ScopeSession:
		}
		live.state[name] = value
	}
	return live, nil
}

// add takes a stored event. Temporary state stays in this copy of the session only.
func (s *liveSession) add(event, kept *session.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastSequence++
	maps.Copy(s.state, event.Actions.StateDelta)
	s.events = append(s.events, kept)
	s.updatedAt = event.Timestamp
}

func (s *liveSession) ID() string      { return s.key.ID }
func (s *liveSession) AppName() string { return s.key.App }
func (s *liveSession) UserID() string  { return s.key.User }

func (s *liveSession) State() session.State { return liveState{s} }

func (s *liveSession) Events() session.Events {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return liveEvents(slices.Clone(s.events))
}

func (s *liveSession) LastUpdateTime() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.updatedAt
}

type liveState struct{ s *liveSession }

func (v liveState) Get(name string) (any, error) {
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	value, ok := v.s.state[name]
	if !ok {
		return nil, session.ErrStateKeyNotExist
	}
	return value, nil
}

func (v liveState) Set(name string, value any) error {
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	v.s.state[name] = value
	return nil
}

func (v liveState) All() iter.Seq2[string, any] {
	v.s.mu.RLock()
	defer v.s.mu.RUnlock()
	return maps.All(maps.Clone(v.s.state))
}

type liveEvents []*session.Event

func (e liveEvents) All() iter.Seq[*session.Event] { return slices.Values(e) }
func (e liveEvents) Len() int                      { return len(e) }

func (e liveEvents) At(i int) *session.Event {
	if i < 0 || i >= len(e) {
		return nil
	}
	return e[i]
}
