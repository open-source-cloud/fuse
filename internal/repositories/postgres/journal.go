package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// JournalRepository implements JournalRepository backed by PostgreSQL + ObjectStore.
type JournalRepository struct {
	pool  *pgxpool.Pool
	store objectstore.ObjectStore
	opts  repositories.StoreOptions
}

// NewJournalRepository creates a new PostgreSQL-backed JournalRepository.
func NewJournalRepository(pool *pgxpool.Pool, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.JournalRepository {
	return &JournalRepository{pool: pool, store: store, opts: repositories.NewStoreOptions(opts)}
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
	if err = saveWrite(r.pool, r.opts, entryRows(workflowID, entries, payloads)); err == nil {
		return nil
	}
	if isUniqueViolation(err) {
		stored, storedErr := r.storedEntries(ctx, workflowID, entries[0].Sequence)
		if storedErr != nil {
			return fmt.Errorf("%w: %w", repositories.ErrUnavailable, storedErr)
		}
		if n := repositories.StoredEntries(stored, entries); n > 0 {
			return r.Append(workflowID, entries[n:]...)
		}
		return fmt.Errorf("%w: %w", repositories.ErrJournalConflict, err)
	}
	return fmt.Errorf("postgres/journal: insert %d entries: %w", len(entries), err)
}

// storedEntries reads what tells entries apart, from a sequence on.
func (r *JournalRepository) storedEntries(ctx context.Context, workflowID string, from uint64) ([]workflow.JournalEntry, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT sequence, entry_type, thread_id, COALESCE(exec_id, ''), created_at
		FROM journal_entries
		WHERE workflow_id = $1 AND sequence >= $2
		ORDER BY sequence
	`, workflowID, from)
	if err != nil {
		return nil, fmt.Errorf("postgres/journal: find stored entries: %w", err)
	}
	defer rows.Close()

	var entries []workflow.JournalEntry
	for rows.Next() {
		var entry workflow.JournalEntry
		if err := rows.Scan(&entry.Sequence, &entry.Type, &entry.ThreadID, &entry.ExecID, &entry.Timestamp); err != nil {
			return nil, fmt.Errorf("postgres/journal: scan stored entry: %w", err)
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
		return nil, fmt.Errorf("postgres/journal: store payloads: %w", err)
	}
	return payloads, nil
}

// entryRows returns the rows of journal entries.
func entryRows(workflowID string, entries []workflow.JournalEntry, payloads []repositories.JournalPayloads) repositories.Write {
	rows := repositories.Rows{Into: addEntries}
	for i, entry := range entries {
		rows.Values = append(rows.Values,
			workflowID, entry.Sequence, string(entry.Type), entry.ThreadID,
			nullIfEmpty(entry.FunctionNodeID), nullIfEmpty(entry.ExecID), nullIfEmpty(entry.State.String()), int16Slice(entry.ParentThreads),
			payloads[i].Input.Key, payloads[i].Result.Key, payloads[i].Data.Key,
			payloads[i].Input.Row, payloads[i].Result.Row, payloads[i].Data.Row, entry.Timestamp,
		)
	}
	return repositories.Write{rows}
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

	entries, payloads, err := loadJournal(ctx, r.pool, r.store, workflowID)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return []workflow.JournalEntry{}, nil
	}
	if err := loadPayloads(ctx, r.store, entries, payloads); err != nil {
		return nil, fmt.Errorf("postgres/journal: fetch payloads: %w", err)
	}
	return entries, nil
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// loadJournal reads the archived entries and the ones in rows. The rows come first: what is archived in
// between is then in both, and never in neither.
func loadJournal(ctx context.Context, db querier, store objectstore.ObjectStore, workflowID string) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	entries, payloads, err := loadJournalRows(ctx, db, workflowID)
	if err != nil {
		return nil, nil, err
	}
	archived, archivedPayloads, err := loadArchived(ctx, db, store, workflowID, entries)
	if err != nil {
		return nil, nil, err
	}
	return append(archived, entries...), append(archivedPayloads, payloads...), nil
}

// loadArchived returns the archived entries that come before the ones in rows.
func loadArchived(ctx context.Context, db querier, store objectstore.ObjectStore, workflowID string, rows []workflow.JournalEntry) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	if !repositories.MayBeArchived(rows) {
		return nil, nil, nil
	}
	var last int64
	err := db.QueryRow(ctx, `SELECT last_sequence FROM journal_archives WHERE workflow_id = $1`, workflowID).Scan(&last)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("postgres/journal: find archive: %w", err)
	}
	entries, payloads, err := repositories.LoadJournalArchive(ctx, store, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres/journal: %w", err)
	}
	n := repositories.ArchivedBefore(entries, rows)
	return entries[:n:n], payloads[:n:n], nil
}

func loadJournalRows(ctx context.Context, db querier, workflowID string) ([]workflow.JournalEntry, []repositories.JournalPayloads, error) {
	rows, err := db.Query(ctx, `
		SELECT sequence, entry_type, thread_id, function_node_id, exec_id,
		       state, parent_threads, input_ref, result_ref, data_ref,
		       input_payload, result_payload, data_payload, created_at
		FROM journal_entries
		WHERE workflow_id = $1
		ORDER BY sequence
	`, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres/journal: load all: %w", err)
	}
	defer rows.Close()

	var entries []workflow.JournalEntry
	var payloads []repositories.JournalPayloads
	for rows.Next() {
		var entry workflow.JournalEntry
		var stored repositories.JournalPayloads
		var entryType string
		var fnNodeID, execID, state *string
		var parentThreads []int16

		err := rows.Scan(
			&entry.Sequence, &entryType, &entry.ThreadID,
			&fnNodeID, &execID, &state, &parentThreads,
			&stored.Input.Key, &stored.Result.Key, &stored.Data.Key,
			&stored.Input.Row, &stored.Result.Row, &stored.Data.Row, &entry.Timestamp,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("postgres/journal: scan row: %w", err)
		}

		entry.Type = workflow.JournalEntryType(entryType)
		if fnNodeID != nil {
			entry.FunctionNodeID = *fnNodeID
		}
		if execID != nil {
			entry.ExecID = *execID
		}
		if state != nil {
			entry.State = workflow.State(*state)
		}
		entry.ParentThreads = uint16Slice(parentThreads)

		entries = append(entries, entry)
		payloads = append(payloads, stored)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("postgres/journal: rows error: %w", err)
	}
	return entries, payloads, nil
}

// LastSequence returns the highest sequence number for a workflow.
func (r *JournalRepository) LastSequence(workflowID string) (uint64, error) {
	ctx := context.Background()

	var seq int64
	err := r.pool.QueryRow(ctx,
		`SELECT GREATEST(
			(SELECT MAX(sequence) FROM journal_entries WHERE workflow_id = $1),
			(SELECT last_sequence FROM journal_archives WHERE workflow_id = $1), 0)`, workflowID,
	).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("postgres/journal: last sequence: %w", err)
	}
	return safeInt64ToUint64(seq), nil
}

// FindFailed returns all step:failed journal entries for the given workflow.
func (r *JournalRepository) FindFailed(workflowID string) ([]workflow.JournalEntry, error) {
	ctx := context.Background()
	rows, err := r.pool.Query(ctx, `
		SELECT sequence, entry_type::TEXT, thread_id, function_node_id, exec_id, created_at
		FROM journal_entries
		WHERE workflow_id = $1 AND entry_type = 'step:failed'
		ORDER BY sequence
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("postgres/journal: find failed: %w", err)
	}
	defer rows.Close()

	var entries []workflow.JournalEntry
	for rows.Next() {
		var e workflow.JournalEntry
		var seq int64
		var threadID int16
		var nodeID, execID *string
		if scanErr := rows.Scan(&seq, &e.Type, &threadID, &nodeID, &execID, &e.Timestamp); scanErr != nil {
			return nil, fmt.Errorf("postgres/journal: scan failed entry: %w", scanErr)
		}
		e.Sequence = safeInt64ToUint64(seq)
		e.ThreadID = safeInt16ToUint16(threadID)
		if nodeID != nil {
			e.FunctionNodeID = *nodeID
		}
		if execID != nil {
			e.ExecID = *execID
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/journal: find failed: %w", err)
	}
	archived, _, err := loadArchived(ctx, r.pool, r.store, workflowID, entries)
	if err != nil {
		return nil, err
	}
	return append(repositories.FailedEntries(archived), entries...), nil
}

// nullIfEmpty returns nil for empty strings, for nullable VARCHAR columns.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// safeUint16ToInt16 converts uint16 to int16 safely.
// Thread IDs in FUSE are uint16 (0–65535); PostgreSQL SMALLINT is int16 (-32768–32767).
// Values above 32767 are stored as their two's-complement int16 representation
// and round-trip correctly through safeInt16ToUint16.
func safeUint16ToInt16(v uint16) int16 {
	return int16(v) //nolint:gosec // intentional two's-complement for SMALLINT storage
}

// safeInt16ToUint16 converts int16 back to uint16.
func safeInt16ToUint16(v int16) uint16 {
	return uint16(v) //nolint:gosec // inverse of safeUint16ToInt16
}

// safeInt64ToUint64 converts int64 to uint64.
// Journal sequences are always non-negative so this is safe.
func safeInt64ToUint64(v int64) uint64 {
	return uint64(v) //nolint:gosec // sequences are always non-negative
}

// int16Slice converts []uint16 to []int16 for PostgreSQL SMALLINT[] compatibility.
func int16Slice(u []uint16) []int16 {
	if u == nil {
		return nil
	}
	s := make([]int16, len(u))
	for i, v := range u {
		s[i] = safeUint16ToInt16(v)
	}
	return s
}

// uint16Slice converts []int16 back to []uint16.
func uint16Slice(s []int16) []uint16 {
	if s == nil {
		return nil
	}
	u := make([]uint16, len(s))
	for i, v := range s {
		u[i] = safeInt16ToUint16(v)
	}
	return u
}
