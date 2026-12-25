package repositories

import "time"

// NewMemorySlotRepositoryAt creates a MemorySlotRepository with its own clock.
func NewMemorySlotRepositoryAt(now func() time.Time) *MemorySlotRepository {
	r := NewMemorySlotRepository()
	r.now = now
	return r
}

// NewMemoryDebounceRepositoryAt creates a MemoryDebounceRepository with its own clock.
func NewMemoryDebounceRepositoryAt(now func() time.Time) *MemoryDebounceRepository {
	r := NewMemoryDebounceRepository()
	r.now = now
	return r
}
