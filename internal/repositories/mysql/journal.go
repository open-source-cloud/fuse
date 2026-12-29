package mysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// JournalRepository implements JournalRepository backed by MySQL + ObjectStore.
// Parent threads are stored in journal_entry_parent_threads, one row per thread.
type JournalRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
	opts  repositories.StoreOptions
}

// NewJournalRepository creates a new MySQL-backed JournalRepository.
func NewJournalRepository(db *sql.DB, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.JournalRepository {
	return &JournalRepository{db: db, store: store, opts: repositories.NewStoreOptions(opts)}
}

func journalObjectKey(workflowID string, sequence uint64, suffix string) string {
	return fmt.Sprintf("workflows/%s/journal/%d/%s", workflowID, sequence, suffix)
}

// Append persists one or more journal entries for a workflow. Entries that are stored already are left as
// they are: a commit whose answer was lost is repeated by the next one.
func (r *JournalRepository) Append(workflowID string, entries ...workflow.JournalEntry) error {
	if len(entries) == 0 {
		return nil
	}
	ctx := context.Background()

	payloads, err := storeJournalPayloads(ctx, r.store, r.opts, workflowID, entries)
	if err != nil {
		return err
	}
	if err = saveWrite(r.db, r.opts, entryRows(workflowID, entries, payloads)); err == nil {
		return nil
	}
	if isDuplicateEntry(err) {
		stored, storedErr := r.storedEntries(ctx, workflowID, entries[0].Sequence)
		if storedErr != nil {
			return fmt.Errorf("%w: %w", repositories.ErrUnavailable, storedErr)
		}
		if n := repositories.StoredEntries(stored, entries); n > 0 {
			return r.Append(workflowID, entries[n:]...)
		}
		return fmt.Errorf("%w: %w", repositories.ErrJournalConflict, err)
	}
	return fmt.Errorf("mysql/journal: insert %d entries: %w", len(entries), err)
}

// storedEntries reads what tells entries apart, from a sequence on.
func (r *JournalRepository) storedEntries(ctx context.Context, workflowID string, from uint64) ([]workflow.JournalEntry, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT sequence, entry_type, thread_id, COALESCE(exec_id, ''), created_at
		FROM journal_entries
		WHERE workflow_id = ? AND sequence >= ?
		ORDER BY sequence
	`, workflowID, from)
	if err != nil {
		return nil, fmt.Errorf("mysql/journal: find stored entries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []workflow.JournalEntry
	for rows.Next() {
		var entry workflow.JournalEntry
		if err := rows.Scan(&entry.Sequence, &entry.Type, &entry.ThreadID, &entry.ExecID, &entry.Timestamp); err != nil {
			return nil, fmt.Errorf("mysql/journal: scan stored entry: %w", err)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

// storeJournalPayloads writes the large payloads of the entries to the object store.
func storeJournalPayloads(ctx context.Context, store objectstore.ObjectStore, opts repositories.StoreOptions, workflowID string, entries []workflow.JournalEntry) ([]repositories.JournalPayloads, error) {
	payloads, err := repositories.StoreJournalPayloads(ctx, store, opts.RowPayloadLimit, entries, func(sequence uint64, name string) string {
		return journalObjectKey(workflowID, sequence, name)
	})
	if err != nil {
		return nil, fmt.Errorf("mysql/journal: store payloads: %w", err)
	}
	return payloads, nil
}

// entryRows returns the rows of journal entries.
func entryRows(workflowID string, entries []workflow.JournalEntry, payloads []repositories.JournalPayloads) repositories.Write {
	rows := repositories.Rows{Into: addEntries}
	parents := repositories.Rows{Into: addParentThreads}
	for i, entry := range entries {
		rows.Values = append(rows.Values,
			workflowID, entry.Sequence, string(entry.Type), entry.ThreadID,
			nullIfEmpty(entry.FunctionNodeID), nullIfEmpty(entry.ExecID), nullIfEmpty(entry.State.String()),
			payloads[i].Input.Key, payloads[i].Result.Key, payloads[i].Data.Key,
			payloads[i].Input.Row, payloads[i].Result.Row, payloads[i].Data.Row, entry.Timestamp.UTC(),
		)
		for pos, parent := range entry.ParentThreads {
			parents.Values = append(parents.Values, workflowID, entry.Sequence, pos, parent)
		}
	}
	return repositories.Write{rows, parents}
}

// LoadAll retrieves the full journal for a workflow, ordered by sequence.
func (r *JournalRepository) LoadAll(workflowID string) ([]workflow.JournalEntry, error) {
	return r.load(workflowID, repositories.LoadJournalPayloads)
}

// LoadSteps retrieves the journal without the inputs, results and data of its entries.
func (r *JournalRepository) LoadSteps(workflowID string) ([]workflow.JournalEntry, error) {
	return r.load(workflowID, func(context.Context, objectstore.ObjectStore, []workflow.JournalEntry, []repositories.JournalPayloads) error {
		return nil
	})
}

type payloadLoader func(context.Context, objectstore.ObjectStore, []workflow.JournalEntry, []repositories.JournalPayloads) error

func (r *JournalRepository) load(workflowID string, loadPayloads payloadLoader) ([]workflow.JournalEntry, error) {
	ctx := context.Background()

	entries, payloads, err := loadJournal(ctx, r.db, r.store, workflowID)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return []workflow.JournalEntry{}, nil
	}

	if err := loadPayloads(ctx, r.store, entries, payloads); err != nil {
		return nil, fmt.Errorf("mysql/journal: fetch payloads: %w", err)
	}
	return entries, nil
}

// loadJournal reads the archived entries and the ones in rows. The rows come first: what is archived in
// between is then in both, and never in neither.
func loadJournal(ctx context.Context, db queryer, store objectstore.ObjectStore, workflowID string) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	entries, payloads, err := loadJournalRows(ctx, db, workflowID)
	if err != nil {
		return nil, nil, err
	}
	if len(entries) > 0 {
		parents, err := loadParentThreads(ctx, db, workflowID)
		if err != nil {
			return nil, nil, err
		}
		for i := range entries {
			entries[i].ParentThreads = parents[entries[i].Sequence]
		}
	}
	archived, archivedPayloads, err := loadArchived(ctx, db, store, workflowID, entries)
	if err != nil {
		return nil, nil, err
	}
	return append(archived, entries...), append(archivedPayloads, payloads...), nil
}

// loadArchived returns the archived entries that come before the ones in rows.
func loadArchived(ctx context.Context, db queryer, store objectstore.ObjectStore, workflowID string, rows []workflow.JournalEntry) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	if !repositories.MayBeArchived(rows) {
		return nil, nil, nil
	}
	var last uint64
	err := db.QueryRowContext(ctx, `SELECT last_sequence FROM journal_archives WHERE workflow_id = ?`, workflowID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("mysql/journal: find archive: %w", err)
	}
	entries, payloads, err := repositories.LoadJournalArchive(ctx, store, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql/journal: %w", err)
	}
	n := repositories.ArchivedBefore(entries, rows)
	return entries[:n:n], payloads[:n:n], nil
}

func loadJournalRows(ctx context.Context, db queryer, workflowID string) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT sequence, entry_type, thread_id, function_node_id, exec_id,
		       state, input_ref, result_ref, data_ref,
		       input_payload, result_payload, data_payload, created_at
		FROM journal_entries
		WHERE workflow_id = ?
		ORDER BY sequence
	`, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("mysql/journal: load all: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var entries []workflow.JournalEntry
	var payloads []repositories.JournalPayloads
	for rows.Next() {
		var entry workflow.JournalEntry
		var stored repositories.JournalPayloads
		var entryType string
		var fnNodeID, execID, state *string
		var createdAt time.Time

		if err := rows.Scan(
			&entry.Sequence, &entryType, &entry.ThreadID,
			&fnNodeID, &execID, &state,
			&stored.Input.Key, &stored.Result.Key, &stored.Data.Key,
			&stored.Input.Row, &stored.Result.Row, &stored.Data.Row, &createdAt,
		); err != nil {
			return nil, nil, fmt.Errorf("mysql/journal: scan row: %w", err)
		}

		entry.Type = workflow.JournalEntryType(entryType)
		entry.Timestamp = createdAt
		if fnNodeID != nil {
			entry.FunctionNodeID = *fnNodeID
		}
		if execID != nil {
			entry.ExecID = *execID
		}
		if state != nil {
			entry.State = workflow.State(*state)
		}
		entries = append(entries, entry)
		payloads = append(payloads, stored)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("mysql/journal: rows error: %w", err)
	}
	return entries, payloads, nil
}

// loadParentThreads returns the parent threads of every entry in a workflow, keyed by sequence.
func loadParentThreads(ctx context.Context, db queryer, workflowID string) (map[uint64][]uint16, error) {
	rows, err := db.QueryContext(ctx, `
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

	var seq uint64
	err := r.db.QueryRowContext(ctx,
		`SELECT GREATEST(
			COALESCE((SELECT MAX(sequence) FROM journal_entries WHERE workflow_id = ?), 0),
			COALESCE((SELECT last_sequence FROM journal_archives WHERE workflow_id = ?), 0))`, workflowID, workflowID,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("mysql/journal: last sequence: %w", err)
	}
	return seq, nil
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
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/journal: find failed: %w", err)
	}
	archived, _, err := loadArchived(ctx, r.db, r.store, workflowID, entries)
	if err != nil {
		return nil, err
	}
	return append(repositories.FailedEntries(archived), entries...), nil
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
