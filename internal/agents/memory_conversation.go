package agents

import (
	"context"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// StartTurn opens a turn, and creates the conversation with its first one.
func (r *MemoryStore) StartTurn(_ context.Context, turn Turn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.turns {
		if t.Run == turn.Run {
			return nil
		}
	}
	if _, exists := r.sessions[turn.Conversation]; !exists {
		r.sessions[turn.Conversation] = &memorySession{session: Session{Key: turn.Conversation, UpdatedAt: turn.StartedAt}}
	}
	turn.EndedAt = nil
	r.turns = append(r.turns, turn)
	return nil
}

// EndTurn closes the turn of a run and adds its events to the conversation.
func (r *MemoryStore) EndTurn(_ context.Context, run RunKey, at time.Time, events []Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.turns {
		turn := &r.turns[i]
		if turn.Run != run || turn.EndedAt != nil {
			continue
		}
		turn.EndedAt = &at
		stored := r.sessions[turn.Conversation]
		for _, e := range events {
			stored.session.LastSequence++
			e.Sequence = stored.session.LastSequence
			stored.events = append(stored.events, e)
		}
		stored.session.UpdatedAt = at
	}
	return nil
}

// DropTurns closes the open turns of a workflow.
func (r *MemoryStore) DropTurns(_ context.Context, id workflow.ID, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.turns {
		if r.turns[i].Run.WorkflowID == id && r.turns[i].EndedAt == nil {
			r.turns[i].EndedAt = &at
		}
	}
	return nil
}

// Turns returns the turns of a conversation, oldest first.
func (r *MemoryStore) Turns(_ context.Context, conversation SessionKey, filter TurnFilter) ([]Turn, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := make([]Turn, 0)
	for _, t := range r.turns {
		if t.Conversation != conversation || (filter.OpenOnly && t.EndedAt != nil) {
			continue
		}
		if filter.WorkflowID == "" || t.Run.WorkflowID == filter.WorkflowID {
			found = append(found, t)
		}
	}
	return found, nil
}

// DeleteIdleConversations deletes the conversations nobody used since the given time.
func (r *MemoryStore) DeleteIdleConversations(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	open := make(map[SessionKey]bool)
	for _, t := range r.turns {
		open[t.Conversation] = open[t.Conversation] || t.EndedAt == nil
	}
	var deleted int64
	for key, stored := range r.sessions {
		if key.App == ConversationApp && !open[key] && stored.session.UpdatedAt.Before(before) {
			r.deleteSession(key)
			deleted++
		}
	}
	return deleted, nil
}
