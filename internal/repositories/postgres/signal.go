package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// SignalRepository is a PostgreSQL-backed SignalRepository (#103). delivered_at is set when
// a replica claims a signal and cleared again if its send fails.
type SignalRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.SignalRepository = (*SignalRepository)(nil)

// NewSignalRepository creates a new PostgreSQL-backed SignalRepository.
func NewSignalRepository(pool *pgxpool.Pool) *SignalRepository {
	return &SignalRepository{pool: pool}
}

// Enqueue stores a signal and sets its id. It returns false when the key already exists.
func (r *SignalRepository) Enqueue(sig *signals.Signal) (bool, error) {
	err := r.pool.QueryRow(context.Background(), `
		INSERT INTO workflow_signals (signal_key, workflow_id, kind, payload)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (signal_key) DO NOTHING
		RETURNING id
	`, sig.Key, sig.WorkflowID.String(), string(sig.Kind), []byte(sig.Payload)).Scan(&sig.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("postgres/signal: enqueue %q: %w", sig.Key, err)
	}
	return true, nil
}

// Claim marks one pending signal as delivered.
func (r *SignalRepository) Claim(id int64) (bool, error) {
	tag, err := r.pool.Exec(context.Background(),
		`UPDATE workflow_signals SET delivered_at = NOW() WHERE id = $1 AND delivered_at IS NULL`, id)
	if err != nil {
		return false, fmt.Errorf("postgres/signal: claim %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimPending claims up to limit pending signals, oldest first.
func (r *SignalRepository) ClaimPending(ownerNodeID string, limit int) ([]*signals.Signal, error) {
	rows, err := r.pool.Query(context.Background(), `
		UPDATE workflow_signals SET delivered_at = NOW()
		WHERE id IN (
			SELECT s.id FROM workflow_signals s
			WHERE s.delivered_at IS NULL
			  AND ($1 = '' OR EXISTS (
			        SELECT 1 FROM workflows w
			        WHERE w.workflow_id = s.workflow_id AND w.claimed_by = $1))
			ORDER BY s.id
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		)
		RETURNING id, signal_key, workflow_id, kind, payload
	`, ownerNodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/signal: claim pending: %w", err)
	}
	defer rows.Close()

	claimed := make([]*signals.Signal, 0)
	for rows.Next() {
		var sig signals.Signal
		var workflowID, kind string
		var payload []byte
		if scanErr := rows.Scan(&sig.ID, &sig.Key, &workflowID, &kind, &payload); scanErr != nil {
			return nil, fmt.Errorf("postgres/signal: scan: %w", scanErr)
		}
		sig.WorkflowID = workflow.ID(workflowID)
		sig.Kind = signals.Kind(kind)
		sig.Payload = payload
		claimed = append(claimed, &sig)
	}
	return claimed, rows.Err()
}

// Release returns a claimed signal to the queue.
func (r *SignalRepository) Release(id int64) error {
	if _, err := r.pool.Exec(context.Background(),
		`UPDATE workflow_signals SET delivered_at = NULL WHERE id = $1`, id); err != nil {
		return fmt.Errorf("postgres/signal: release %d: %w", id, err)
	}
	return nil
}

// DropForEndedWorkflows marks pending signals of ended workflows as delivered.
func (r *SignalRepository) DropForEndedWorkflows() (int, error) {
	tag, err := r.pool.Exec(context.Background(), `
		UPDATE workflow_signals s SET delivered_at = NOW()
		FROM workflows w
		WHERE w.workflow_id = s.workflow_id
		  AND s.delivered_at IS NULL
		  AND w.state IN ('finished', 'error', 'cancelled')
	`)
	if err != nil {
		return 0, fmt.Errorf("postgres/signal: drop ended: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
