package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// RetentionRepository implements RetentionRepository backed by PostgreSQL + ObjectStore.
type RetentionRepository struct {
	pool  *pgxpool.Pool
	store objectstore.ObjectStore
}

// NewRetentionRepository creates a new PostgreSQL-backed RetentionRepository.
func NewRetentionRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.RetentionRepository {
	return &RetentionRepository{pool: pool, store: store}
}

// expiredCondition selects expired rows of "workflows w". $1 is the retention in microseconds. A
// parent that is kept may still read the output of its sub-workflow, for example when it is
// retried, so the sub-workflow is kept with it.
const expiredCondition = `
	w.state IN ('finished', 'error', 'cancelled')
	AND w.updated_at < NOW() - $1::bigint * INTERVAL '1 microsecond'
	AND NOT EXISTS (
		SELECT 1 FROM sub_workflow_refs r
		JOIN workflows p ON p.workflow_id = r.parent_workflow_id
		WHERE r.child_workflow_id = w.workflow_id
		  AND (p.state NOT IN ('finished', 'error', 'cancelled')
		       OR p.updated_at >= NOW() - $1::bigint * INTERVAL '1 microsecond'))
	AND NOT EXISTS (
		SELECT 1 FROM sub_workflow_refs r
		JOIN workflows c ON c.workflow_id = r.child_workflow_id
		WHERE r.parent_workflow_id = w.workflow_id
		  AND c.state NOT IN ('finished', 'error', 'cancelled'))`

// unarchivedCondition selects rows of "workflows w" with a journal to archive. $1 is the age in
// microseconds. Sub-workflows need no care here: an archived journal can still be read.
const unarchivedCondition = `
	w.state IN ('finished', 'error', 'cancelled')
	AND w.updated_at < NOW() - $1::bigint * INTERVAL '1 microsecond'
	AND EXISTS (SELECT 1 FROM journal_entries j WHERE j.workflow_id = w.workflow_id)`

// executionDeletes removes the rows of one execution, children first. Rows of
// execution_trace_steps, execution_trace_undos, approval_recipients, ai_run_spend, run_metadata, run_ends,
// run_end_notices, execution_replays and journal_archives go by cascade.
var executionDeletes = []string{
	`DELETE FROM journal_entries WHERE workflow_id = $1`,
	`DELETE FROM execution_traces WHERE workflow_id = $1`,
	`DELETE FROM awakeables WHERE workflow_id = $1`,
	`DELETE FROM approvals WHERE workflow_id = $1`,
	`DELETE FROM workflow_signals WHERE workflow_id = $1`,
	`DELETE FROM schedule_runs WHERE workflow_id = $1`,
	`DELETE FROM sub_workflow_refs WHERE parent_workflow_id = $1`,
	`DELETE FROM sub_workflow_refs WHERE child_workflow_id = $1`,
	`DELETE FROM workflows WHERE workflow_id = $1`,
}

// FindExpired returns expired executions in row order.
func (r *RetentionRepository) FindExpired(retention time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	return r.find(expiredCondition, retention, afterRowID, limit)
}

// FindUnarchived returns ended executions whose journal can be archived, in row order.
func (r *RetentionRepository) FindUnarchived(after time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	return r.find(unarchivedCondition, after, afterRowID, limit)
}

func (r *RetentionRepository) find(condition string, age time.Duration, afterRowID int64, limit int) ([]repositories.ExpiredExecution, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT w.id, w.workflow_id FROM workflows w
		WHERE w.id > $2 AND `+condition+`
		ORDER BY w.id
		LIMIT $3
	`, age.Microseconds(), afterRowID, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/retention: find: %w", err)
	}
	expired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repositories.ExpiredExecution])
	if err != nil {
		return nil, fmt.Errorf("postgres/retention: find: %w", err)
	}
	return expired, nil
}

// Delete removes one expired execution. The stored payloads go first, while the row is locked: if
// that fails the rows stay, and the next cleanup finds the execution again.
func (r *RetentionRepository) Delete(workflowID string, retention time.Duration) (bool, error) {
	ctx := context.Background()

	var deleted bool
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var rowID int64
		err := tx.QueryRow(ctx, `
			SELECT w.id FROM workflows w
			WHERE w.workflow_id = $2 AND `+expiredCondition+`
			FOR UPDATE OF w SKIP LOCKED
		`, retention.Microseconds(), workflowID).Scan(&rowID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("postgres/retention: lock: %w", err)
		}

		rows, err := tx.Query(ctx, `SELECT awakeable_id FROM awakeables WHERE workflow_id = $1`, workflowID)
		if err != nil {
			return fmt.Errorf("postgres/retention: list awakeables: %w", err)
		}
		awakeables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("postgres/retention: list awakeables: %w", err)
		}
		if err := repositories.DeleteExecutionObjects(ctx, r.store, workflowID, awakeables); err != nil {
			return fmt.Errorf("postgres/retention: delete payloads: %w", err)
		}
		for _, stmt := range executionDeletes {
			if _, err := tx.Exec(ctx, stmt, workflowID); err != nil {
				return fmt.Errorf("postgres/retention: delete rows: %w", err)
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
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var rowID int64
		err := tx.QueryRow(ctx, `
			SELECT w.id FROM workflows w
			WHERE w.workflow_id = $2 AND `+unarchivedCondition+`
			FOR UPDATE OF w SKIP LOCKED
		`, after.Microseconds(), workflowID).Scan(&rowID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("postgres/retention: lock: %w", err)
		}

		entries, payloads, err := loadJournal(ctx, tx, r.store, workflowID)
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return nil
		}
		if err := repositories.StoreJournalArchive(ctx, r.store, workflowID, entries, payloads); err != nil {
			return fmt.Errorf("postgres/retention: archive journal: %w", err)
		}
		last := entries[len(entries)-1].Sequence
		if _, err := tx.Exec(ctx, `
			INSERT INTO journal_archives (workflow_id, last_sequence) VALUES ($1, $2)
			ON CONFLICT (workflow_id) DO UPDATE SET last_sequence = EXCLUDED.last_sequence, archived_at = NOW()
		`, workflowID, last); err != nil {
			return fmt.Errorf("postgres/retention: save archive: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM journal_entries WHERE workflow_id = $1 AND sequence <= $2`, workflowID, last); err != nil {
			return fmt.Errorf("postgres/retention: delete archived entries: %w", err)
		}
		archived = true
		return nil
	})
	return archived && err == nil, err
}
