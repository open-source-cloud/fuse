// Package agents holds what the engine remembers about ai/agent runs, so a run survives a restart
// or a move to another replica without repeating what it already did (ADR-0070).
package agents

import (
	"context"
	"errors"
	"time"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrSessionExists is returned when a session is created twice.
	ErrSessionExists = errors.New("agent session already exists")
	// ErrSessionNotFound is returned when no session has the key.
	ErrSessionNotFound = errors.New("agent session not found")
	// ErrConflict is returned when another executor wrote to the same session or run first. The
	// caller lost the run and must stop: the other executor finishes it.
	ErrConflict = errors.New("another executor is running this agent")
	// ErrRunNotFound is returned when a node execution has no agent run.
	ErrRunNotFound = errors.New("agent run not found")
	// ErrWaitNotFound is returned when no open tool call waits under an execution id.
	ErrWaitNotFound = errors.New("agent tool wait not found")
)

// SessionKey identifies a session.
type SessionKey struct {
	App  string
	User string
	ID   string
}

// Session is a stored conversation without its events.
type Session struct {
	Key SessionKey
	// WorkflowID is the workflow the session belongs to and is deleted with. Empty for a session
	// that outlives the workflows that use it.
	WorkflowID workflow.ID
	// LastSequence is the number of the latest event, 0 without events.
	LastSequence int64
	UpdatedAt    time.Time
	// State holds the values of the session, its user and its app.
	State []StateValue
}

// StateScope says who shares a state value.
type StateScope string

const (
	// ScopeApp values are shared by every session of an app.
	ScopeApp StateScope = "app"
	// ScopeUser values are shared by the sessions of one user.
	ScopeUser StateScope = "user"
	// ScopeSession values belong to one session.
	ScopeSession StateScope = "session"
)

// StateValue is one named value. Name has no scope prefix, and Value is encoded by the caller.
type StateValue struct {
	Scope StateScope
	Name  string
	Value []byte
}

// Event is one stored turn of a session: a message, an answer, a tool call or its result.
type Event struct {
	Sequence     int64
	ID           string
	InvocationID string
	Author       string
	OccurredAt   time.Time
	// Payload is the event as the agent library encodes it. Fuse stores it without reading it.
	Payload []byte
}

// EventFilter narrows the events of a session. Zero fields do not filter.
type EventFilter struct {
	// After keeps the events at or after this time.
	After time.Time
	// AfterSequence keeps the events with a higher number.
	AfterSequence int64
	// Last keeps only this many of the latest events.
	Last int
}

// SessionStore keeps sessions, their events and their state.
type SessionStore interface {
	// CreateSession stores a session with its state. It returns ErrSessionExists for a known key.
	CreateSession(ctx context.Context, s Session) error
	// FindSession returns a session with the state it shares, or ErrSessionNotFound.
	FindSession(ctx context.Context, key SessionKey) (*Session, error)
	// ListSessions returns the sessions of an app, or of one user when user is not empty, the most
	// recently updated last.
	ListSessions(ctx context.Context, app, user string) ([]*Session, error)
	// DeleteSession removes a session with its events and its own state. An unknown key is no error.
	DeleteSession(ctx context.Context, key SessionKey) error
	// Events returns the events of a session, oldest first.
	Events(ctx context.Context, key SessionKey, filter EventFilter) ([]Event, error)
	// AppendEvent stores event e as number e.Sequence and changes the given state values, all or
	// nothing. It returns ErrConflict when the latest event is not number e.Sequence-1, and
	// ErrSessionNotFound for an unknown key.
	AppendEvent(ctx context.Context, key SessionKey, e Event, state []StateValue) error
}

// RunKey identifies the run of one agent node execution.
type RunKey struct {
	WorkflowID workflow.ID
	ExecID     workflow.ExecID
}

// Run is what one agent node execution used so far, over every process that worked on it.
type Run struct {
	Key       RunKey
	StartedAt time.Time
	Usage     llm.Usage
	// Worked is the time spent on the run, without the time no process worked on it.
	Worked time.Duration
}

// CallStatus is the state of a tool call.
type CallStatus string

const (
	// CallRunning is a call that started and has no outcome yet.
	CallRunning CallStatus = "running"
	// CallSucceeded is a call with a result.
	CallSucceeded CallStatus = "succeeded"
	// CallFailed is a call that ended with an error.
	CallFailed CallStatus = "failed"
	// CallUnknown is a call that was cut off, so its effects may or may not have happened.
	CallUnknown CallStatus = "unknown"
)

// ToolCall is the record of one tool call of a run. It is written before the tool starts.
type ToolCall struct {
	Run RunKey
	// Turn is the number of the model turn that asked for the call, from 1.
	Turn int
	// CallID tells the calls of one turn apart.
	CallID string
	Tool   string
	// Fingerprint is a hash of the tool and its arguments: equal calls have the same one.
	Fingerprint string
	Status      CallStatus
	StartedAt   time.Time
	FinishedAt  *time.Time
	// Result is the encoded result of a call that succeeded.
	Result []byte
	// Error is what the model read about a call that did not.
	Error string
}

// OutcomeUnknown is what the model reads about a call that was cut off.
const OutcomeUnknown = "the engine restarted while this call was running, so it may or may not have taken effect. " +
	"It was not run again. If you can, check with another tool whether it happened, and say in your answer that it is not confirmed"

// WaitState says how far the engine got with a tool call it runs for an agent.
type WaitState string

const (
	// WaitRequested is a call the agent asked for and the engine has not started.
	WaitRequested WaitState = "requested"
	// WaitStarted is a call the engine started.
	WaitStarted WaitState = "started"
	// WaitAccepted is a call whose function answered that its result comes later.
	WaitAccepted WaitState = "accepted"
)

// Wait is a slow tool call. The agent stops after asking for it, the engine runs it, and the agent
// goes on once all its waits have an outcome. A wait is open while its call is running.
type Wait struct {
	// Call identifies the tool call.
	Call ToolCall
	// ExecID is the execution id the call runs under, so its result does not count as the agent's.
	ExecID     workflow.ExecID
	FunctionID string
	State      WaitState
	// Restartable calls may be started again with the same execution id after a restart.
	Restartable bool
	// Reference is the id of what the call waits for: a sub-workflow or an awakeable.
	Reference string
	// WakeAt is when a sleep ends or a wait for an event gives up.
	WakeAt *time.Time
	// Input holds the arguments the model wrote. Bound holds the inputs fixed on the node, where
	// credentials are still references. Both are encoded objects.
	Input []byte
	Bound []byte
}

// RunStore keeps agent runs and their tool calls.
type RunStore interface {
	// StartRun stores the run, or returns the stored one when the node execution already has it.
	StartRun(ctx context.Context, key RunKey, at time.Time) (*Run, error)
	// AddUsage adds tokens and working time to a run.
	AddUsage(ctx context.Context, key RunKey, usage llm.Usage, worked time.Duration) error
	// StartCall stores a call as running. It returns ErrConflict when the call is already stored.
	StartCall(ctx context.Context, call ToolCall) error
	// StartWait stores a slow call as running together with its wait, all or nothing. It returns
	// ErrConflict when the call is already stored.
	StartWait(ctx context.Context, w Wait) error
	// SetWaitState changes how far the engine got with a wait.
	SetWaitState(ctx context.Context, execID workflow.ExecID, state WaitState) error
	// Waits returns the open waits of a run in the order the model asked for them.
	Waits(ctx context.Context, key RunKey) ([]Wait, error)
	// FindWait returns the open wait of a workflow with the given execution id, or ErrWaitNotFound.
	FindWait(ctx context.Context, id workflow.ID, execID workflow.ExecID) (*Wait, error)
	// FinishCall stores the outcome of a running call: its status, end, result and error. It returns
	// ErrConflict when the call is not running anymore.
	FinishCall(ctx context.Context, call ToolCall) error
	// Calls returns the tool calls of a run in the order they started.
	Calls(ctx context.Context, key RunKey) ([]ToolCall, error)
}

// Store keeps everything about agent runs.
type Store interface {
	SessionStore
	RunStore
	ConversationStore
	MemoryKeeper
}
