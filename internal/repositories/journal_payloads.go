package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// StoredPayload is where the JSON of a payload is: in the database row itself, or in the object store
// under a key (ADR-0102). Both are empty when there is no payload.
type StoredPayload struct {
	Row []byte
	Key *string
}

// Load decodes the payload into dst and reports whether there was one.
func (p StoredPayload) Load(ctx context.Context, store objectstore.ObjectStore, dst any) (bool, error) {
	data := p.Row
	if data == nil {
		if p.Key == nil || *p.Key == "" {
			return false, nil
		}
		var err error
		if data, err = store.Get(ctx, *p.Key); err != nil {
			return false, fmt.Errorf("get %q: %w", *p.Key, err)
		}
	}
	return true, json.Unmarshal(data, dst)
}

// JournalPayloads are the payloads of one journal entry.
type JournalPayloads struct {
	Input, Result, Data StoredPayload
}

// StoreJournalPayloads writes the large payloads of entries to the object store and returns what goes in
// the rows. key names the object of an entry.
func StoreJournalPayloads(ctx context.Context, store objectstore.ObjectStore, rowLimit int, entries []workflow.JournalEntry, key func(sequence uint64, name string) string) ([]JournalPayloads, error) {
	payloads := make([]JournalPayloads, len(entries))
	batch := NewPayloadBatch(store, rowLimit)
	for i, entry := range entries {
		var err error
		if entry.Input != nil {
			payloads[i].Input, err = batch.Add(key(entry.Sequence, "input.json"), entry.Input)
		}
		if entry.Result != nil && err == nil {
			payloads[i].Result, err = batch.Add(key(entry.Sequence, "result.json"), entry.Result)
		}
		if entry.Data != nil && err == nil {
			payloads[i].Data, err = batch.Add(key(entry.Sequence, "data.json"), entry.Data)
		}
		if err != nil {
			return nil, fmt.Errorf("entry seq=%d: %w", entry.Sequence, err)
		}
	}
	return payloads, batch.Store(ctx)
}

// LoadJournalPayloads fills the payloads of entries, reading several objects at once.
func LoadJournalPayloads(ctx context.Context, store objectstore.ObjectStore, entries []workflow.JournalEntry, payloads []JournalPayloads) error {
	return loadJournalPayloads(ctx, store, entries, payloads, false)
}

// LoadJournalPayloadsLeft does the same for a reader that only shows the entries: a payload that is
// gone from the object store stays empty, so the rest can still be read.
func LoadJournalPayloadsLeft(ctx context.Context, store objectstore.ObjectStore, entries []workflow.JournalEntry, payloads []JournalPayloads) error {
	return loadJournalPayloads(ctx, store, entries, payloads, true)
}

func loadJournalPayloads(ctx context.Context, store objectstore.ObjectStore, entries []workflow.JournalEntry, payloads []JournalPayloads, allowMissing bool) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(ObjectStoreParallelism)
	load := func(p StoredPayload, name string, sequence uint64, dst any) {
		read := func() error {
			_, err := p.Load(gctx, store, dst)
			if allowMissing && errors.Is(err, objectstore.ErrObjectNotFound) {
				log.Warn().Err(err).Msg("journal entry shown without a payload that is missing")
				return nil
			}
			if err != nil {
				return fmt.Errorf("%s of entry seq=%d: %w", name, sequence, err)
			}
			return nil
		}
		if p.Row == nil && p.Key == nil {
			return
		}
		g.Go(read)
	}
	for i := range entries {
		load(payloads[i].Input, "input", entries[i].Sequence, &entries[i].Input)
		load(payloads[i].Result, "result", entries[i].Sequence, &entries[i].Result)
		load(payloads[i].Data, "data", entries[i].Sequence, &entries[i].Data)
	}
	return g.Wait()
}

// StoredEntries returns how many of the entries, from the first on, are among the stored ones.
func StoredEntries(stored, entries []workflow.JournalEntry) int {
	n := 0
	for n < len(stored) && n < len(entries) {
		a, b := stored[n], entries[n]
		same := a.Sequence == b.Sequence && a.Type == b.Type && a.ThreadID == b.ThreadID && a.ExecID == b.ExecID &&
			a.Timestamp.Sub(b.Timestamp).Abs() <= time.Microsecond // the precision of the databases
		if !same {
			break
		}
		n++
	}
	return n
}
