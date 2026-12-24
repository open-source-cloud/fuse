package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/failure"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// FailureRepository is a PostgreSQL-backed FailureRepository (ADR-0057).
type FailureRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.FailureRepository = (*FailureRepository)(nil)

// NewFailureRepository creates a new PostgreSQL-backed FailureRepository.
func NewFailureRepository(pool *pgxpool.Pool) *FailureRepository {
	return &FailureRepository{pool: pool}
}

// Create stores a failure and its notices, unless the workflow already has one.
func (r *FailureRepository) Create(f *failure.Failure) (bool, error) {
	ctx := context.Background()
	created := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO workflow_failures (workflow_id, node_id, error, failed_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (workflow_id) DO NOTHING
		`, f.WorkflowID.String(), f.NodeID, f.Error, f.FailedAt.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		created = true
		for _, n := range f.Notices {
			if _, err := tx.Exec(ctx, `
				INSERT INTO failure_notices (workflow_id, position, channel, status, next_attempt_at)
				VALUES ($1, $2, $3, $4, $5)
			`, f.WorkflowID.String(), n.Position, n.Channel, string(n.Status), n.NextAttemptAt.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("postgres/failure: create: %w", err)
	}
	return created, nil
}

// FindByWorkflow returns the failure of a workflow, with its notices in order.
func (r *FailureRepository) FindByWorkflow(workflowID string) (*failure.Failure, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT f.node_id, f.error, f.failed_at,
			n.position, n.channel, n.status, n.attempts, n.next_attempt_at, n.sent_at, n.error
		FROM workflow_failures f
		JOIN failure_notices n ON n.workflow_id = f.workflow_id
		WHERE f.workflow_id = $1
		ORDER BY n.position
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("postgres/failure: find: %w", err)
	}
	defer rows.Close()

	f := &failure.Failure{WorkflowID: workflow.ID(workflowID)}
	for rows.Next() {
		var n failure.Notice
		if err := rows.Scan(&f.NodeID, &f.Error, &f.FailedAt,
			&n.Position, &n.Channel, &n.Status, &n.Attempts, &n.NextAttemptAt, &n.SentAt, &n.Error); err != nil {
			return nil, fmt.Errorf("postgres/failure: scan: %w", err)
		}
		f.Notices = append(f.Notices, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/failure: find: %w", err)
	}
	if len(f.Notices) == 0 {
		return nil, repositories.ErrFailureNotFound
	}
	return f, nil
}

// FindPending returns the notices that still have to be sent, the most urgent first.
func (r *FailureRepository) FindPending(limit int) ([]failure.PendingNotice, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT workflow_id, position, next_attempt_at FROM failure_notices
		WHERE status = 'pending' ORDER BY next_attempt_at LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/failure: find pending: %w", err)
	}
	defer rows.Close()

	pending := make([]failure.PendingNotice, 0)
	for rows.Next() {
		var p failure.PendingNotice
		var workflowID string
		if err := rows.Scan(&workflowID, &p.Position, &p.NextAttemptAt); err != nil {
			return nil, fmt.Errorf("postgres/failure: scan pending: %w", err)
		}
		p.WorkflowID = workflow.ID(workflowID)
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

// Claim takes a due notice until the given time and counts an attempt.
func (r *FailureRepository) Claim(workflowID string, position int, now, until time.Time) (bool, error) {
	tag, err := r.pool.Exec(context.Background(), `
		UPDATE failure_notices SET attempts = attempts + 1, next_attempt_at = $1
		WHERE workflow_id = $2 AND position = $3 AND status = 'pending' AND next_attempt_at <= $4
	`, until.UTC(), workflowID, position, now.UTC())
	if err != nil {
		return false, fmt.Errorf("postgres/failure: claim: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Update stores the status, next attempt, sent time and error of a notice.
func (r *FailureRepository) Update(workflowID string, n failure.Notice) error {
	if _, err := r.pool.Exec(context.Background(), `
		UPDATE failure_notices SET status = $1, next_attempt_at = $2, sent_at = $3, error = $4
		WHERE workflow_id = $5 AND position = $6
	`, string(n.Status), n.NextAttemptAt.UTC(), n.SentAt, n.Error, workflowID, n.Position); err != nil {
		return fmt.Errorf("postgres/failure: update: %w", err)
	}
	return nil
}
