package repositories

import (
	"context"
	"encoding/json"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// ObjectStoreParallelism is how many object store requests one repository call makes at once.
const ObjectStoreParallelism = 16

// PayloadBatch collects JSON payloads and stores them at the same time, so a call that writes many
// waits about as long as for one (ADR-0066). Store them before opening the database transaction
// that refers to them: it then does not hold a connection during the requests.
type PayloadBatch struct {
	store    objectstore.ObjectStore
	payloads map[string][]byte
}

// NewPayloadBatch creates an empty batch.
func NewPayloadBatch(store objectstore.ObjectStore) *PayloadBatch {
	return &PayloadBatch{store: store, payloads: map[string][]byte{}}
}

// Add encodes v as JSON under key and returns the reference to keep in the database. A second
// payload under the same key replaces the first.
func (b *PayloadBatch) Add(key string, v any) (*string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal %q: %w", key, err)
	}
	b.payloads[key] = data
	return &key, nil
}

// Store writes every payload and returns the first error.
func (b *PayloadBatch) Store(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(ObjectStoreParallelism)
	for key, data := range b.payloads {
		g.Go(func() error {
			if err := b.store.Put(gctx, key, data); err != nil {
				return fmt.Errorf("put %q: %w", key, err)
			}
			return nil
		})
	}
	return g.Wait()
}
