package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// RetentionRepository implements RetentionRepository backed by MySQL + ObjectStore.
type RetentionRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
}

// NewRetentionRepository creates a new MySQL-backed RetentionRepository.
func NewRetentionRepository(db *sql.DB, store objectstore.ObjectStore) repositories.RetentionRepository {
	return &RetentionRepository{db: db, store: store}
}

// expiredCondition selects expired rows of "workflows w". It takes the retention in microseconds
// twice. A parent that is kept may still read the output of its sub-workflow, for example when
// it is retried, so the sub-workflow is kept with it.
const expiredCondition = `
	w.state IN ('finished', 'error', 'cancelled')
	AND w.updated_at < NOW(6) - INTERVAL ? MICROSECOND
	AND NOT EXISTS (
		SELECT 1 FROM sub_workflow_refs r
		JOIN workflows p ON p.workflow_id = r.parent_workflow_id
		WHERE r.child_workflow_id = w.workflow_id
		  AND (p.state NOT IN ('finished', 'error', 'cancelled')
		       OR p.updated_at >= NOW(6) - INTERVAL ? MICROSECOND))
	AND NOT EXISTS (
		SELECT 1 FROM sub_workflow_refs r
		JOIN workflows c ON c.workflow_id = r.child_workflow_id
		WHERE r.parent_workflow_id = w.workflow_id
		  AND c.state NOT IN ('finished', 'error', 'cancelled'))`

// unarchivedCondition selects rows of "workflows w" with a journal to archive. It takes the age in
// microseconds. Sub-workflows need no care here: an archived journal can still be read.
const unarchivedCondition = `
	w.state IN ('finished', 'error', 'cancelled')
	AND w.updated_at < NOW(6) - INTERVAL ? MICROSECOND
	AND EXISTS (SELECT 1 FROM journal_entries j WHERE j.workflow_id = w.workflow_id)`

// executionDeletes removes the rows of one execution, children first. Rows of
// journal_entry_parent_threads, execution_trace_steps, execution_trace_undos, approval_recipients, ai_run_spend,
// run_metadata, run_ends, run_end_notices, execution_replays and journal_archives go by cascade.
var executionDeletes = []string{
	`DELETE FROM journal_entries WHERE workflow_id = ?`,
	`DELETE FROM execution_traces WHERE workflow_id = ?`,
	`DELETE FROM awakeables WHERE workflow_id = ?`,
	`DELETE FROM approvals WHERE workflow_id = ?`,
	`DELETE FROM workflow_signals WHERE workflow_id = ?`,
	`DELETE FROM schedule_runs WHERE workflow_id = ?`,
	`DELETE FROM sub_workflow_refs WHERE parent_workflow_id = ?`,
	`DELETE FROM sub_workflow_refs WHERE child_workflow_id = ?`,
	`DELETE FROM workflows WHERE workflow_id = ?`,
}

// FindExpired returns expired executions in row order.
func (r *RetentionRepository) FindExpired(retention time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	age := retention.Microseconds()
	return r.find(expiredCondition, afterRowID, age, age, limit)
}

// FindUnarchived returns ended executions whose journal can be archived, in row order.
func (r *RetentionRepository) FindUnarchived(after time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	return r.find(unarchivedCondition, afterRowID, after.Microseconds(), limit)
}

// find takes the row to start after, what the condition needs and the limit.
func (r *RetentionRepository) find(condition string, args ...any) ([]repositories.ExpiredExecution, error) {
	//nolint:gosec // the condition is one of the constants above; values are bound as args
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT w.id, w.workflow_id FROM workflows w
		WHERE w.id > ? AND `+condition+`
		ORDER BY w.id
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/retention: find: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var expired []repositories.ExpiredExecution
	for rows.Next() {
		var e repositories.ExpiredExecution
		if err := rows.Scan(&e.RowID, &e.WorkflowID); err != nil {
			return nil, fmt.Errorf("mysql/retention: scan: %w", err)
		}
		expired = append(expired, e)
	}
	return expired, rows.Err()
}

// Delete removes one expired execution. The stored payloads go first, while the row is locked: if
// that fails the rows stay, and the next cleanup finds the execution again.
func (r *RetentionRepository) Delete(workflowID string, retention time.Duration) (bool, error) {
	ctx := context.Background()
	age := retention.Microseconds()

	var deleted bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		deleted = false
		var rowID int64
		err := tx.QueryRowContext(ctx, `
			SELECT w.id FROM workflows w
			WHERE w.workflow_id = ? AND `+expiredCondition+`
			FOR UPDATE OF w SKIP LOCKED
		`, workflowID, age, age).Scan(&rowID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mysql/retention: lock: %w", err)
		}

		awakeables, err := awakeableIDs(ctx, tx, workflowID)
		if err != nil {
			return err
		}
		if err := repositories.DeleteExecutionObjects(ctx, r.store, workflowID, awakeables); err != nil {
			return fmt.Errorf("mysql/retention: delete payloads: %w", err)
		}
		for _, stmt := range executionDeletes {
			if _, err := tx.ExecContext(ctx, stmt, workflowID); err != nil {
				return fmt.Errorf("mysql/retention: delete rows: %w", err)
			}
		}
		deleted = true
		return nil
	})
	return deleted && err == nil, err
}

// Archive moves the journal of one execution to the object store. The object is written while the row is
// locked and before the entries go: if anything fails they stay, and the next cleanup starts again.
func (r *RetentionRepository) Archive(workflowID string, after time.Duration) (bool, error) {
	ctx := context.Background()

	var archived bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		archived = false
		var rowID int64
		err := tx.QueryRowContext(ctx, `
			SELECT w.id FROM workflows w
			WHERE w.workflow_id = ? AND `+unarchivedCondition+`
			FOR UPDATE OF w SKIP LOCKED
		`, workflowID, after.Microseconds()).Scan(&rowID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mysql/retention: lock: %w", err)
		}

		entries, payloads, err := loadJournal(ctx, tx, r.store, workflowID)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		if err := repositories.StoreJournalArchive(ctx, r.store, workflowID, entries, payloads); err != nil {
			return fmt.Errorf("mysql/retention: archive journal: %w", err)
		}
		last := entries[len(entries)-1].Sequence
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO journal_archives (workflow_id, last_sequence) VALUES (?, ?) AS new
			ON DUPLICATE KEY UPDATE last_sequence = new.last_sequence, archived_at = CURRENT_TIMESTAMP(6)
		`, workflowID, last); err != nil {
			return fmt.Errorf("mysql/retention: save archive: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM journal_entries WHERE workflow_id = ? AND sequence <= ?`, workflowID, last); err != nil {
			return fmt.Errorf("mysql/retention: delete archived entries: %w", err)
		}
		archived = true
		return nil
	})
	return archived && err == nil, err
}

func awakeableIDs(ctx context.Context, tx *sql.Tx, workflowID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT awakeable_id FROM awakeables WHERE workflow_id = ?`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/retention: list awakeables: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("mysql/retention: scan awakeable: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
