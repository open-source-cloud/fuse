package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	driver "github.com/go-sql-driver/mysql"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// FailureRepository is a MySQL-backed FailureRepository (ADR-0057).
type FailureRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.FailureRepository = (*FailureRepository)(nil)

// NewFailureRepository creates a new MySQL-backed FailureRepository.
func NewFailureRepository(db *sql.DB) *FailureRepository {
	return &FailureRepository{db: db}
}

// Create stores a failure and its notices, unless the workflow already has one.
func (r *FailureRepository) Create(f *failure.Failure) (bool, error) {
	ctx := context.Background()
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO workflow_failures (workflow_id, node_id, error, failed_at) VALUES (?, ?, ?, ?)
		`, f.WorkflowID.String(), f.NodeID, f.Error, f.FailedAt.UTC()); err != nil {
			return err
		}
		for _, n := range f.Notices {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO failure_notices (workflow_id, position, channel, status, next_attempt_at)
				VALUES (?, ?, ?, ?, ?)
			`, f.WorkflowID.String(), n.Position, n.Channel, string(n.Status), n.NextAttemptAt.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	var mysqlErr *driver.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == errDuplicateEntry {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mysql/failure: create: %w", err)
	}
	return true, nil
}

// FindByWorkflow returns the failure of a workflow, with its notices in order.
func (r *FailureRepository) FindByWorkflow(workflowID string) (*failure.Failure, error) {
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT f.node_id, f.error, f.failed_at,
			n.position, n.channel, n.status, n.attempts, n.next_attempt_at, n.sent_at, n.error
		FROM workflow_failures f
		JOIN failure_notices n ON n.workflow_id = f.workflow_id
		WHERE f.workflow_id = ?
		ORDER BY n.position
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/failure: find: %w", err)
	}
	defer func() { _ = rows.Close() }()

	f := &failure.Failure{WorkflowID: workflow.ID(workflowID)}
	for rows.Next() {
		var n failure.Notice
		if err := rows.Scan(&f.NodeID, &f.Error, &f.FailedAt,
			&n.Position, &n.Channel, &n.Status, &n.Attempts, &n.NextAttemptAt, &n.SentAt, &n.Error); err != nil {
			return nil, fmt.Errorf("mysql/failure: scan: %w", err)
		}
		f.Notices = append(f.Notices, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/failure: find: %w", err)
	}
	if len(f.Notices) == 0 {
		return nil, repositories.ErrFailureNotFound
	}
	return f, nil
}

// FindPending returns the notices that still have to be sent, the most urgent first.
func (r *FailureRepository) FindPending(limit int) ([]failure.PendingNotice, error) {
	rows, err := r.db.QueryContext(context.Background(), `
		SELECT workflow_id, position, next_attempt_at FROM failure_notices
		WHERE status = 'pending' ORDER BY next_attempt_at LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("mysql/failure: find pending: %w", err)
	}
	defer func() { _ = rows.Close() }()

	pending := make([]failure.PendingNotice, 0)
	for rows.Next() {
		var p failure.PendingNotice
		var workflowID string
		if err := rows.Scan(&workflowID, &p.Position, &p.NextAttemptAt); err != nil {
			return nil, fmt.Errorf("mysql/failure: scan pending: %w", err)
		}
		p.WorkflowID = workflow.ID(workflowID)
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

// Claim takes a due notice until the given time and counts an attempt.
func (r *FailureRepository) Claim(workflowID string, position int, now, until time.Time) (bool, error) {
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE failure_notices SET attempts = attempts + 1, next_attempt_at = ?
		WHERE workflow_id = ? AND position = ? AND status = 'pending' AND next_attempt_at <= ?
	`, until.UTC(), workflowID, position, now.UTC())
	if err != nil {
		return false, fmt.Errorf("mysql/failure: claim: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mysql/failure: claim: %w", err)
	}
	return n == 1, nil
}

// Update stores the status, next attempt, sent time and error of a notice.
func (r *FailureRepository) Update(workflowID string, n failure.Notice) error {
	if _, err := r.db.ExecContext(context.Background(), `
		UPDATE failure_notices SET status = ?, next_attempt_at = ?, sent_at = ?, error = ?
		WHERE workflow_id = ? AND position = ?
	`, string(n.Status), n.NextAttemptAt.UTC(), n.SentAt, n.Error, workflowID, n.Position); err != nil {
		return fmt.Errorf("mysql/failure: update: %w", err)
	}
	return nil
}
