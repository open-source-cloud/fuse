package agents

import (
	"context"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// ConversationApp is the app of the sessions that hold conversations.
	ConversationApp = "fuse_conversation"
	// runApp is the app of the sessions of single runs. It is also the name of the agent in adk-go.
	runApp = "fuse_agent"
	// MaxConversationID is the longest id a caller may choose for a conversation.
	MaxConversationID = 128
)

// ConversationKey returns the session of a conversation. Its id only has a meaning inside one
// workflow schema and environment, so nobody reads a conversation of another one by knowing its id.
func ConversationKey(environment, schemaID, id string) SessionKey {
	return SessionKey{App: ConversationApp, User: environment + "/" + schemaID, ID: id}
}

// RunSessionKey returns the session in which one agent run works.
func RunSessionKey(execID workflow.ExecID) SessionKey {
	return SessionKey{App: runApp, User: "run", ID: execID.String()}
}

// Turn is one message of a conversation and the agent run that answers it (ADR-0072). While the turn
// is open its events are only in the session of the run. They join the conversation when it ends, so
// two messages answered at the same time do not mix.
type Turn struct {
	Conversation SessionKey
	Run          RunKey
	Message      string
	StartedAt    time.Time
	EndedAt      *time.Time
}

// TurnFilter narrows the turns of a conversation. Zero fields do not filter.
type TurnFilter struct {
	WorkflowID workflow.ID
	OpenOnly   bool
}

// ConversationStore keeps the turns of conversations. The conversation itself is a session.
type ConversationStore interface {
	// StartTurn opens a turn, and creates the conversation with its first one. A turn the run
	// already has stays as it is.
	StartTurn(ctx context.Context, turn Turn) error
	// EndTurn closes the turn of a run and adds its events to the conversation, all or nothing. The
	// store numbers the events. Without an open turn it changes nothing, so it can be repeated.
	EndTurn(ctx context.Context, run RunKey, at time.Time, events []Event) error
	// DropTurns closes the open turns of a workflow without adding anything to the conversation.
	DropTurns(ctx context.Context, id workflow.ID, at time.Time) error
	// Turns returns the turns of a conversation, oldest first.
	Turns(ctx context.Context, conversation SessionKey, filter TurnFilter) ([]Turn, error)
	// DeleteIdleConversations deletes the conversations without an open turn that nobody used since
	// the given time, and returns how many.
	DeleteIdleConversations(ctx context.Context, before time.Time) (int64, error)
}
