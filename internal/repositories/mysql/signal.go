package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	driver "github.com/go-sql-driver/mysql"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// errDuplicateEntry is the MySQL error number for a unique key violation.
const errDuplicateEntry = 1062

func isDuplicateEntry(err error) bool {
	var mysqlErr *driver.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == errDuplicateEntry
}

// SignalRepository is a MySQL-backed SignalRepository (#103). delivered_at is set when a
// replica claims a signal and cleared again if its send fails.
type SignalRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.SignalRepository = (*SignalRepository)(nil)

// NewSignalRepository creates a new MySQL-backed SignalRepository.
func NewSignalRepository(db *sql.DB) *SignalRepository {
	return &SignalRepository{db: db}
}

// Enqueue stores a signal and sets its id. It returns false when the key already exists.
func (r *SignalRepository) Enqueue(sig *signals.Signal) (bool, error) {
	res, err := r.db.ExecContext(context.Background(), `
		INSERT INTO workflow_signals (signal_key, workflow_id, kind, payload)
		VALUES (?, ?, ?, ?)
	`, sig.Key, sig.WorkflowID.String(), string(sig.Kind), []byte(sig.Payload))
	if isDuplicateEntry(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mysql/signal: enqueue %q: %w", sig.Key, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return false, fmt.Errorf("mysql/signal: enqueue %q: %w", sig.Key, err)
	}
	sig.ID = id
	return true, nil
}

// Claim marks one pending signal as delivered.
func (r *SignalRepository) Claim(id int64) (bool, error) {
	res, err := r.db.ExecContext(context.Background(),
		`UPDATE workflow_signals SET delivered_at = NOW(6) WHERE id = ? AND delivered_at IS NULL`, id)
	if err != nil {
		return false, fmt.Errorf("mysql/signal: claim %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mysql/signal: claim %d: %w", id, err)
	}
	return n == 1, nil
}

// ClaimPending claims up to limit pending signals, oldest first. MySQL has no
// UPDATE ... RETURNING, so the rows are locked with SELECT ... FOR UPDATE SKIP LOCKED and
// marked delivered in the same transaction.
func (r *SignalRepository) ClaimPending(ownerNodeID string, limit int) ([]*signals.Signal, error) {
	ctx := context.Background()

	var claimed []*signals.Signal
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		pending, err := lockPendingSignals(ctx, tx, ownerNodeID, limit)
		if err != nil || len(pending) == 0 {
			claimed = pending
			return err
		}

		ids := make([]any, len(pending))
		for i, sig := range pending {
			ids[i] = sig.ID
		}
		//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
		if _, err := tx.ExecContext(ctx,
			`UPDATE workflow_signals SET delivered_at = NOW(6) WHERE id IN (`+inPlaceholders(len(ids))+`)`,
			ids...); err != nil {
			return fmt.Errorf("mysql/signal: claim pending: %w", err)
		}
		claimed = pending
		return nil
	})
	if err != nil {
		return nil, err
	}
	if claimed == nil {
		claimed = make([]*signals.Signal, 0)
	}
	return claimed, nil
}

// lockPendingSignals selects and row-locks pending signals, skipping rows other replicas hold.
// With ownerNodeID set, only signals of workflows that node has claimed are returned.
func lockPendingSignals(ctx context.Context, tx *sql.Tx, ownerNodeID string, limit int) ([]*signals.Signal, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT s.id, s.signal_key, s.workflow_id, s.kind, s.payload FROM workflow_signals s
		WHERE s.delivered_at IS NULL
		  AND (? = '' OR EXISTS (
		        SELECT 1 FROM workflows w
		        WHERE w.workflow_id = s.workflow_id AND w.claimed_by = ?))
		ORDER BY s.id
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	`, ownerNodeID, ownerNodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("mysql/signal: select pending: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var pending []*signals.Signal
	for rows.Next() {
		var sig signals.Signal
		var workflowID, kind string
		var payload []byte
		if err := rows.Scan(&sig.ID, &sig.Key, &workflowID, &kind, &payload); err != nil {
			return nil, fmt.Errorf("mysql/signal: scan: %w", err)
		}
		sig.WorkflowID = workflow.ID(workflowID)
		sig.Kind = signals.Kind(kind)
		sig.Payload = payload
		pending = append(pending, &sig)
	}
	return pending, rows.Err()
}

// Release returns a claimed signal to the queue.
func (r *SignalRepository) Release(id int64) error {
	if _, err := r.db.ExecContext(context.Background(),
		`UPDATE workflow_signals SET delivered_at = NULL WHERE id = ?`, id); err != nil {
		return fmt.Errorf("mysql/signal: release %d: %w", id, err)
	}
	return nil
}

// DropForEndedWorkflows marks pending signals of ended workflows as delivered.
func (r *SignalRepository) DropForEndedWorkflows() (int, error) {
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE workflow_signals s
		JOIN workflows w ON w.workflow_id = s.workflow_id
		SET s.delivered_at = NOW(6)
		WHERE s.delivered_at IS NULL
		  AND w.state IN ('finished', 'error', 'cancelled')
	`)
	if err != nil {
		return 0, fmt.Errorf("mysql/signal: drop ended: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("mysql/signal: drop ended: %w", err)
	}
	return int(n), nil
}
