package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// ObjectStoreParallelism is how many object store requests one repository call makes at once.
const ObjectStoreParallelism = 16

// PayloadBatch collects JSON payloads and stores them at the same time, so a call that writes many
// waits about as long as for one (ADR-0066). Store them before opening the database transaction
// that refers to them: it then does not hold a connection during the requests. A small payload makes no
// request: it goes in the row (ADR-0102).
type PayloadBatch struct {
	store    objectstore.ObjectStore
	rowLimit int
	payloads map[string][]byte
}

// NewPayloadBatch creates an empty batch. Payloads up to rowLimit bytes are kept for the row; with 0
// all go to the object store.
func NewPayloadBatch(store objectstore.ObjectStore, rowLimit int) *PayloadBatch {
	return &PayloadBatch{store: store, rowLimit: rowLimit, payloads: map[string][]byte{}}
}

// Add encodes v as JSON and returns what to keep in the database: the payload when it is small, and its
// key otherwise. A second payload under the same key replaces the first.
func (b *PayloadBatch) Add(key string, v any) (StoredPayload, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return StoredPayload{}, fmt.Errorf("marshal %q: %w", key, err)
	}
	if len(data) <= b.rowLimit {
		return StoredPayload{Row: data}, nil
	}
	b.payloads[key] = data
	return StoredPayload{Key: &key}, nil
}

// Store writes every payload and returns the first error.
func (b *PayloadBatch) Store(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(ObjectStoreParallelism)
	for key, data := range b.payloads {
		g.Go(func() error {
			err := b.store.Put(gctx, key, data)
			switch {
			case errors.Is(err, objectstore.ErrHTMLRefused):
				return fmt.Errorf("put %q: %w", key, err)
			case err != nil:
				return fmt.Errorf("put %q: %w: %w", key, ErrUnavailable, err)
			}
			return nil
		})
	}
	return g.Wait()
}
