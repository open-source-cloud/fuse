package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runend"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// RunEndRepository is a PostgreSQL-backed RunEndRepository (ADR-0099).
type RunEndRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.RunEndRepository = (*RunEndRepository)(nil)

// NewRunEndRepository creates a new PostgreSQL-backed RunEndRepository.
func NewRunEndRepository(pool *pgxpool.Pool) *RunEndRepository {
	return &RunEndRepository{pool: pool}
}

// Create stores an ending and its notices, unless it is already there.
func (r *RunEndRepository) Create(end *runend.End) (bool, error) {
	ctx := context.Background()
	created := false
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO run_ends (workflow_id, sequence, state, node_id, error, ended_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (workflow_id, sequence) DO NOTHING
		`, end.WorkflowID.String(), end.Sequence, end.State, end.NodeID, end.Error, end.EndedAt.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		created = true
		for _, n := range end.Notices {
			if _, err := tx.Exec(ctx, `
				INSERT INTO run_end_notices (workflow_id, sequence, source, position, status, next_attempt_at)
				VALUES ($1, $2, $3, $4, $5, $6)
			`, end.WorkflowID.String(), end.Sequence, string(n.Source), n.Position, string(n.Status), n.NextAttemptAt.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("postgres/runend: create: %w", err)
	}
	return created, nil
}

// FindByWorkflow returns the endings of a run with their notices, the oldest first.
func (r *RunEndRepository) FindByWorkflow(workflowID string) ([]*runend.End, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT e.sequence, e.state, e.node_id, e.error, e.ended_at,
			n.source, n.position, n.status, n.attempts, n.next_attempt_at, n.sent_at, n.error
		FROM run_ends e
		JOIN run_end_notices n ON n.workflow_id = e.workflow_id AND n.sequence = e.sequence
		WHERE e.workflow_id = $1
		ORDER BY e.sequence, n.source, n.position
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("postgres/runend: find: %w", err)
	}
	defer rows.Close()

	ends := make([]*runend.End, 0)
	for rows.Next() {
		e, n := runend.End{WorkflowID: workflow.ID(workflowID)}, runend.Notice{}
		if err := rows.Scan(&e.Sequence, &e.State, &e.NodeID, &e.Error, &e.EndedAt,
			&n.Source, &n.Position, &n.Status, &n.Attempts, &n.NextAttemptAt, &n.SentAt, &n.Error); err != nil {
			return nil, fmt.Errorf("postgres/runend: scan: %w", err)
		}
		if last := len(ends) - 1; last < 0 || ends[last].Sequence != e.Sequence {
			ends = append(ends, &e)
		}
		last := ends[len(ends)-1]
		last.Notices = append(last.Notices, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/runend: find: %w", err)
	}
	return ends, nil
}

// FindPending returns the notices that still have to be sent, the most urgent first.
func (r *RunEndRepository) FindPending(limit int) ([]runend.PendingNotice, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT workflow_id, sequence, source, position, next_attempt_at FROM run_end_notices
		WHERE status = 'pending' ORDER BY next_attempt_at LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/runend: find pending: %w", err)
	}
	defer rows.Close()

	pending := make([]runend.PendingNotice, 0)
	for rows.Next() {
		var p runend.PendingNotice
		if err := rows.Scan(&p.WorkflowID, &p.Sequence, &p.Source, &p.Position, &p.NextAttemptAt); err != nil {
			return nil, fmt.Errorf("postgres/runend: scan pending: %w", err)
		}
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

// Claim takes a due notice until the given time and counts an attempt.
func (r *RunEndRepository) Claim(key runend.Key, now, until time.Time) (bool, error) {
	tag, err := r.pool.Exec(context.Background(), `
		UPDATE run_end_notices SET attempts = attempts + 1, next_attempt_at = $1
		WHERE workflow_id = $2 AND sequence = $3 AND source = $4 AND position = $5
			AND status = 'pending' AND next_attempt_at <= $6
	`, until.UTC(), key.WorkflowID.String(), key.Sequence, string(key.Source), key.Position, now.UTC())
	if err != nil {
		return false, fmt.Errorf("postgres/runend: claim: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// Update stores the status, next attempt, sent time and error of a notice.
func (r *RunEndRepository) Update(key runend.Key, n runend.Notice) error {
	if _, err := r.pool.Exec(context.Background(), `
		UPDATE run_end_notices SET status = $1, next_attempt_at = $2, sent_at = $3, error = $4
		WHERE workflow_id = $5 AND sequence = $6 AND source = $7 AND position = $8
	`, string(n.Status), n.NextAttemptAt.UTC(), n.SentAt, n.Error,
		key.WorkflowID.String(), key.Sequence, string(key.Source), key.Position); err != nil {
		return fmt.Errorf("postgres/runend: update: %w", err)
	}
	return nil
}
