package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
	"golang.org/x/sync/errgroup"
)

// JournalRepository implements JournalRepository backed by MySQL + ObjectStore.
// Parent threads are stored in journal_entry_parent_threads, one row per thread.
type JournalRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
}

// NewJournalRepository creates a new MySQL-backed JournalRepository.
func NewJournalRepository(db *sql.DB, store objectstore.ObjectStore) repositories.JournalRepository {
	return &JournalRepository{db: db, store: store}
}

func journalObjectKey(workflowID string, sequence uint64, suffix string) string {
	return fmt.Sprintf("workflows/%s/journal/%d/%s", workflowID, sequence, suffix)
}

// Append persists one or more journal entries for a workflow.
func (r *JournalRepository) Append(workflowID string, entries ...workflow.JournalEntry) error {
	ctx := context.Background()

	refs, err := storeJournalPayloads(ctx, r.store, workflowID, entries)
	if err != nil {
		return err
	}
	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		return insertJournalEntries(ctx, tx, workflowID, entries, refs)
	})
}

// storeJournalPayloads writes the payloads of the entries to the object store.
func storeJournalPayloads(ctx context.Context, store objectstore.ObjectStore, workflowID string, entries []workflow.JournalEntry) ([]journalRefs, error) {
	refs := make([]journalRefs, len(entries))
	batch := repositories.NewPayloadBatch(store)
	for i, entry := range entries {
		var err error
		if refs[i], err = addJournalPayloads(batch, workflowID, entry); err != nil {
			return nil, fmt.Errorf("mysql/journal: entry seq=%d: %w", entry.Sequence, err)
		}
	}
	if err := batch.Store(ctx); err != nil {
		return nil, fmt.Errorf("mysql/journal: store payloads: %w", err)
	}
	return refs, nil
}

func insertJournalEntries(ctx context.Context, tx *sql.Tx, workflowID string, entries []workflow.JournalEntry, refs []journalRefs) error {
	for i, entry := range entries {
		if err := appendEntry(ctx, tx, workflowID, entry, refs[i]); err != nil {
			return err
		}
	}
	return nil
}

// journalRefs are the object store keys of an entry's payloads, nil for the ones it does not have.
type journalRefs struct {
	input, result, data *string
}

func addJournalPayloads(batch *repositories.PayloadBatch, workflowID string, entry workflow.JournalEntry) (refs journalRefs, err error) {
	if entry.Input != nil {
		if refs.input, err = batch.Add(journalObjectKey(workflowID, entry.Sequence, "input.json"), entry.Input); err != nil {
			return refs, err
		}
	}
	if entry.Result != nil {
		if refs.result, err = batch.Add(journalObjectKey(workflowID, entry.Sequence, "result.json"), entry.Result); err != nil {
			return refs, err
		}
	}
	if entry.Data != nil {
		if refs.data, err = batch.Add(journalObjectKey(workflowID, entry.Sequence, "data.json"), entry.Data); err != nil {
			return refs, err
		}
	}
	return refs, nil
}

func appendEntry(ctx context.Context, tx *sql.Tx, workflowID string, entry workflow.JournalEntry, refs journalRefs) error {
	var state *string
	if entry.State != "" {
		s := entry.State.String()
		state = &s
	}

	_, err := tx.ExecContext(ctx, `
		INSERT INTO journal_entries (
			workflow_id, sequence, entry_type, thread_id,
			function_node_id, exec_id, state,
			input_ref, result_ref, data_ref, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		workflowID, entry.Sequence, string(entry.Type), entry.ThreadID,
		nullIfEmpty(entry.FunctionNodeID), nullIfEmpty(entry.ExecID), state,
		refs.input, refs.result, refs.data, entry.Timestamp.UTC(),
	)
	if err != nil {
		return fmt.Errorf("mysql/journal: insert entry seq=%d: %w", entry.Sequence, err)
	}

	for pos, parent := range entry.ParentThreads {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO journal_entry_parent_threads (workflow_id, sequence, position, parent_thread_id)
			VALUES (?, ?, ?, ?)
		`, workflowID, entry.Sequence, pos, parent)
		if err != nil {
			return fmt.Errorf("mysql/journal: insert parent thread seq=%d: %w", entry.Sequence, err)
		}
	}
	return nil
}

type journalRow struct {
	entry     workflow.JournalEntry
	inputRef  *string
	resultRef *string
	dataRef   *string
}

// LoadAll retrieves the full journal for a workflow, ordered by sequence.
func (r *JournalRepository) LoadAll(workflowID string) ([]workflow.JournalEntry, error) {
	ctx := context.Background()

	entryRows, err := r.loadRows(ctx, workflowID)
	if err != nil {
		return nil, err
	}
	if len(entryRows) == 0 {
		return []workflow.JournalEntry{}, nil
	}

	// Fetch payloads in parallel with bounded concurrency.
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(10)
	entries := make([]workflow.JournalEntry, len(entryRows))

	for i := range entryRows {
		entries[i] = entryRows[i].entry
		er := entryRows[i]
		idx := i

		if er.inputRef != nil {
			ref := *er.inputRef
			g.Go(func() error {
				var m map[string]any
				if err := getJSON(gctx, r.store, ref, &m); err != nil {
					return fmt.Errorf("fetch input seq=%d: %w", entries[idx].Sequence, err)
				}
				entries[idx].Input = m
				return nil
			})
		}
		if er.resultRef != nil {
			ref := *er.resultRef
			g.Go(func() error {
				var fr pkgwf.FunctionResult
				if err := getJSON(gctx, r.store, ref, &fr); err != nil {
					return fmt.Errorf("fetch result seq=%d: %w", entries[idx].Sequence, err)
				}
				entries[idx].Result = &fr
				return nil
			})
		}
		if er.dataRef != nil {
			ref := *er.dataRef
			g.Go(func() error {
				var m map[string]any
				if err := getJSON(gctx, r.store, ref, &m); err != nil {
					return fmt.Errorf("fetch data seq=%d: %w", entries[idx].Sequence, err)
				}
				entries[idx].Data = m
				return nil
			})
		}
	}

	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("mysql/journal: fetch payloads: %w", err)
	}
	return entries, nil
}

// LoadSteps retrieves the journal without the inputs, results and data of its entries.
func (r *JournalRepository) LoadSteps(workflowID string) ([]workflow.JournalEntry, error) {
	rows, err := r.loadRows(context.Background(), workflowID)
	entries := make([]workflow.JournalEntry, len(rows))
	for i := range rows {
		entries[i] = rows[i].entry
	}
	return entries, err
}

func (r *JournalRepository) loadRows(ctx context.Context, workflowID string) ([]journalRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT sequence, entry_type, thread_id, function_node_id, exec_id,
		       state, input_ref, result_ref, data_ref, created_at
		FROM journal_entries
		WHERE workflow_id = ?
		ORDER BY sequence
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/journal: load all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []journalRow
	for rows.Next() {
		var jr journalRow
		var entryType string
		var fnNodeID, execID, state *string
		var createdAt time.Time

		if err := rows.Scan(
			&jr.entry.Sequence, &entryType, &jr.entry.ThreadID,
			&fnNodeID, &execID, &state,
			&jr.inputRef, &jr.resultRef, &jr.dataRef, &createdAt,
		); err != nil {
			return nil, fmt.Errorf("mysql/journal: scan row: %w", err)
		}

		jr.entry.Type = workflow.JournalEntryType(entryType)
		jr.entry.Timestamp = createdAt
		if fnNodeID != nil {
			jr.entry.FunctionNodeID = *fnNodeID
		}
		if execID != nil {
			jr.entry.ExecID = *execID
		}
		if state != nil {
			jr.entry.State = workflow.State(*state)
		}
		out = append(out, jr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/journal: rows error: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	parents, err := r.loadParentThreads(ctx, workflowID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].entry.ParentThreads = parents[out[i].entry.Sequence]
	}
	return out, nil
}

// loadParentThreads returns the parent threads of every entry in a workflow, keyed by sequence.
func (r *JournalRepository) loadParentThreads(ctx context.Context, workflowID string) (map[uint64][]uint16, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT sequence, parent_thread_id
		FROM journal_entry_parent_threads
		WHERE workflow_id = ?
		ORDER BY sequence, position
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/journal: load parent threads: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[uint64][]uint16{}
	for rows.Next() {
		var seq uint64
		var parent uint16
		if err := rows.Scan(&seq, &parent); err != nil {
			return nil, fmt.Errorf("mysql/journal: scan parent thread: %w", err)
		}
		out[seq] = append(out[seq], parent)
	}
	return out, rows.Err()
}

// LastSequence returns the highest sequence number for a workflow.
func (r *JournalRepository) LastSequence(workflowID string) (uint64, error) {
	ctx := context.Background()

	var seq sql.Null[uint64]
	err := r.db.QueryRowContext(ctx,
		`SELECT MAX(sequence) FROM journal_entries WHERE workflow_id = ?`, workflowID,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("mysql/journal: last sequence: %w", err)
	}
	return seq.V, nil
}

// FindFailed returns all step:failed journal entries for the given workflow.
func (r *JournalRepository) FindFailed(workflowID string) ([]workflow.JournalEntry, error) {
	ctx := context.Background()
	rows, err := r.db.QueryContext(ctx, `
		SELECT sequence, entry_type, thread_id, function_node_id, exec_id, created_at
		FROM journal_entries
		WHERE workflow_id = ? AND entry_type = 'step:failed'
		ORDER BY sequence
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/journal: find failed: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []workflow.JournalEntry
	for rows.Next() {
		var e workflow.JournalEntry
		var entryType string
		var nodeID, execID *string
		if scanErr := rows.Scan(&e.Sequence, &entryType, &e.ThreadID, &nodeID, &execID, &e.Timestamp); scanErr != nil {
			return nil, fmt.Errorf("mysql/journal: scan failed entry: %w", scanErr)
		}
		e.Type = workflow.JournalEntryType(entryType)
		if nodeID != nil {
			e.FunctionNodeID = *nodeID
		}
		if execID != nil {
			e.ExecID = *execID
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// putJSON marshals v to JSON and stores it in the object store, returning the key.
func putJSON(ctx context.Context, store objectstore.ObjectStore, key string, v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal: %w", err)
	}
	if err := store.Put(ctx, key, data); err != nil {
		return "", fmt.Errorf("put %q: %w", key, err)
	}
	return key, nil
}

// getJSON fetches a JSON object from the store and unmarshals it into dst.
func getJSON(ctx context.Context, store objectstore.ObjectStore, key string, dst any) error {
	data, err := store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("get %q: %w", key, err)
	}
	return json.Unmarshal(data, dst)
}
