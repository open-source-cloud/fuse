package agents

import (
	"context"
	"time"
)

// MaxMemoryID is the longest id a caller may choose for a memory.
const MaxMemoryID = 128

// MemoryKey names what an agent remembers about one person or thing, across conversations
// (ADR-0074). Like the id of a conversation, the id only has a meaning inside one workflow schema
// and environment.
type MemoryKey struct {
	Environment string
	SchemaID    string
	ID          string
}

// Memory is one message an agent remembers.
type Memory struct {
	// EventID is the id of the event the message comes from. A store keeps each event once.
	EventID string
	Author  string
	At      time.Time
	Text    string
}

// MemoryKeeper keeps what agents remember. Which memories fit a question is decided by the caller.
type MemoryKeeper interface {
	// Remember adds memories, all or nothing. The ones it already has stay as they are.
	Remember(ctx context.Context, key MemoryKey, memories []Memory) error
	// Recall returns the latest memories, newest first, at most limit.
	Recall(ctx context.Context, key MemoryKey, limit int) ([]Memory, error)
	// Forget deletes all memories of a key, and returns how many.
	Forget(ctx context.Context, key MemoryKey) (int64, error)
	// ForgetOlder deletes the memories from before the given time, and returns how many.
	ForgetOlder(ctx context.Context, before time.Time) (int64, error)
}
