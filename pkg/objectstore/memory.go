package objectstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"
	"time"
)

// MemoryObjectStore is an in-memory implementation of ObjectStore for dev/test.
// Not safe for multi-process use; all data is lost on process exit.
type MemoryObjectStore struct {
	mu      sync.RWMutex
	objects map[string][]byte
	written map[string]time.Time
}

// NewMemoryObjectStore creates a new in-memory object store.
func NewMemoryObjectStore() *MemoryObjectStore {
	return &MemoryObjectStore{
		objects: make(map[string][]byte),
		written: make(map[string]time.Time),
	}
}

// Put stores data under the given key in memory.
func (m *MemoryObjectStore) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	cp := make([]byte, len(data))
	copy(cp, data)
	m.objects[key] = cp
	m.written[key] = time.Now()
	return nil
}

// PutStream stores what r returns under the given key in memory.
func (m *MemoryObjectStore) PutStream(ctx context.Context, key string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("objectstore/memory: put %q: %w", key, err)
	}
	return m.Put(ctx, key, data)
}

// Open reads the object from the byte at offset on.
func (m *MemoryObjectStore) Open(_ context.Context, key string, offset int64) (io.ReadCloser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, ErrObjectNotFound
	}
	// Put replaces the slice of a key and never changes it, so reading without the lock is safe.
	return io.NopCloser(bytes.NewReader(data[min(offset, int64(len(data))):])), nil
}

// Size returns the object's size in bytes.
func (m *MemoryObjectStore) Size(_ context.Context, key string) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objects[key]
	if !ok {
		return 0, ErrObjectNotFound
	}
	return int64(len(data)), nil
}

// Get retrieves data by key from memory.
func (m *MemoryObjectStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	data, ok := m.objects[key]
	if !ok {
		return nil, ErrObjectNotFound
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	return cp, nil
}

// Delete removes the object at the given key from memory.
func (m *MemoryObjectStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.objects, key)
	delete(m.written, key)
	return nil
}

// DeletePrefix removes every object under the prefix from memory.
func (m *MemoryObjectStore) DeletePrefix(_ context.Context, prefix string) error {
	if err := checkPrefix(prefix); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			delete(m.objects, key)
			delete(m.written, key)
		}
	}
	return nil
}

// Exists checks whether a key exists in memory.
func (m *MemoryObjectStore) Exists(_ context.Context, key string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	_, ok := m.objects[key]
	return ok, nil
}

// Folders goes through the names of the folders under prefix.
func (m *MemoryObjectStore) Folders(_ context.Context, prefix string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield("", err)
			return
		}
		m.mu.RLock()
		folders := make(map[string]struct{})
		for key := range m.objects {
			if rest, ok := strings.CutPrefix(key, prefix); ok {
				if folder, _, ok := strings.Cut(rest, "/"); ok {
					folders[folder] = struct{}{}
				}
			}
		}
		m.mu.RUnlock()
		for folder := range folders {
			if !yield(folder, nil) {
				return
			}
		}
	}
}

// LastModified returns when an object under prefix was last written.
func (m *MemoryObjectStore) LastModified(_ context.Context, prefix string) (time.Time, error) {
	if err := checkPrefix(prefix); err != nil {
		return time.Time{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	var newest time.Time
	for key, written := range m.written {
		if strings.HasPrefix(key, prefix) && written.After(newest) {
			newest = written
		}
	}
	if newest.IsZero() {
		return time.Time{}, ErrObjectNotFound
	}
	return newest, nil
}
