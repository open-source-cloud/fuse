package agents

import (
	"cmp"
	"context"
	"slices"
	"time"
)

// Remember adds memories.
func (r *MemoryStore) Remember(_ context.Context, key MemoryKey, memories []Memory) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range memories {
		if !slices.ContainsFunc(r.memories[key], func(known Memory) bool { return known.EventID == m.EventID }) {
			r.memories[key] = append(r.memories[key], m)
		}
	}
	return nil
}

// Recall returns the latest memories, newest first.
func (r *MemoryStore) Recall(_ context.Context, key MemoryKey, limit int) ([]Memory, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := append([]Memory{}, r.memories[key]...)
	slices.Reverse(found) // of two with the same time, the one added last comes first
	slices.SortStableFunc(found, func(a, b Memory) int { return cmp.Compare(b.At.UnixNano(), a.At.UnixNano()) })
	return found[:min(len(found), limit)], nil
}

// Forget deletes all memories of a key.
func (r *MemoryStore) Forget(_ context.Context, key MemoryKey) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	deleted := len(r.memories[key])
	delete(r.memories, key)
	return int64(deleted), nil
}

// ForgetOlder deletes the memories from before the given time.
func (r *MemoryStore) ForgetOlder(_ context.Context, before time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var deleted int
	for key, memories := range r.memories {
		kept := slices.DeleteFunc(slices.Clone(memories), func(m Memory) bool { return m.At.Before(before) })
		deleted += len(memories) - len(kept)
		r.memories[key] = kept
		if len(kept) == 0 {
			delete(r.memories, key)
		}
	}
	return int64(deleted), nil
}
