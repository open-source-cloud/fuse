package repositories

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// maxCachedDefinitionBytes bounds the memory one DefinitionCache uses.
const maxCachedDefinitionBytes = 32 << 20

// DefinitionCache keeps schema and package definitions in memory, so that reading one does not cost
// an object store request each time (ADR-0066). The database row stays the authority: a definition
// is only reused while its row still has the key and the update time it was read with, so a change
// made by another replica is seen at once.
//
// This holds because a repository writes the object first and updates the row after it.
type DefinitionCache struct {
	store    objectstore.ObjectStore
	maxBytes int

	mu      sync.Mutex
	entries map[string]cachedDefinition
	bytes   int
}

type cachedDefinition struct {
	updatedAt time.Time
	data      []byte
}

// NewDefinitionCache creates an empty cache in front of store.
func NewDefinitionCache(store objectstore.ObjectStore) *DefinitionCache {
	return &DefinitionCache{store: store, maxBytes: maxCachedDefinitionBytes, entries: map[string]cachedDefinition{}}
}

// Get returns the definition stored under key, whose database row was last updated at updatedAt.
// The caller must not change the returned bytes.
func (c *DefinitionCache) Get(ctx context.Context, key string, updatedAt time.Time) ([]byte, error) {
	c.mu.Lock()
	cached, ok := c.entries[key]
	c.mu.Unlock()
	if ok && cached.updatedAt.Equal(updatedAt) {
		return cached.data, nil
	}

	data, err := c.store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	c.put(key, cachedDefinition{updatedAt: updatedAt, data: data})
	return data, nil
}

func (c *DefinitionCache) put(key string, d cachedDefinition) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(key)
	if len(d.data) > c.maxBytes {
		return
	}
	for other := range c.entries {
		if c.bytes+len(d.data) <= c.maxBytes {
			break
		}
		c.remove(other)
	}
	c.entries[key] = d
	c.bytes += len(d.data)
}

func (c *DefinitionCache) remove(key string) {
	c.bytes -= len(c.entries[key].data)
	delete(c.entries, key)
}

// DefinitionRef is what a database row says about where its definition is.
type DefinitionRef struct {
	Key       string
	UpdatedAt time.Time
}

// GetAll returns the definitions in the order of refs, reading several at once. One that is missing
// from the object store is nil.
func (c *DefinitionCache) GetAll(ctx context.Context, refs []DefinitionRef) ([][]byte, error) {
	out := make([][]byte, len(refs))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(ObjectStoreParallelism)
	for i, ref := range refs {
		g.Go(func() error {
			data, err := c.Get(gctx, ref.Key, ref.UpdatedAt)
			if errors.Is(err, objectstore.ErrObjectNotFound) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("get object %q: %w", ref.Key, err)
			}
			out[i] = data
			return nil
		})
	}
	return out, g.Wait()
}
