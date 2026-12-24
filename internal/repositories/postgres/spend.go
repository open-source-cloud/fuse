package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
)

// SpendRepository is a PostgreSQL-backed SpendRepository (ADR-0058).
type SpendRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.SpendRepository = (*SpendRepository)(nil)

// NewSpendRepository creates a new PostgreSQL-backed SpendRepository.
func NewSpendRepository(pool *pgxpool.Pool) *SpendRepository {
	return &SpendRepository{pool: pool}
}

// Add records a charge on its run and on its schema's day.
func (r *SpendRepository) Add(c spend.Charge) error {
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if c.WorkflowID != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ai_run_spend (workflow_id, cost_nano_usd) VALUES ($1, $2)
				ON CONFLICT (workflow_id) DO UPDATE
					SET cost_nano_usd = ai_run_spend.cost_nano_usd + EXCLUDED.cost_nano_usd
			`, c.WorkflowID, int64(c.Cost)); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO ai_daily_spend (day, schema_id, cost_nano_usd) VALUES ($1, $2, $3)
			ON CONFLICT (day, schema_id) DO UPDATE
				SET cost_nano_usd = ai_daily_spend.cost_nano_usd + EXCLUDED.cost_nano_usd
		`, spend.Day(c.At), c.SchemaID, int64(c.Cost))
		return err
	})
	if err != nil {
		return fmt.Errorf("postgres/spend: add: %w", err)
	}
	return nil
}

// Totals returns what was spent in the day and month of at.
func (r *SpendRepository) Totals(workflowID, schemaID string, at time.Time) (spend.Totals, error) {
	ctx := context.Background()
	var t spend.Totals
	err := r.pool.QueryRow(ctx, `SELECT cost_nano_usd FROM ai_run_spend WHERE workflow_id = $1`, workflowID).Scan(&t.Run)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return spend.Totals{}, fmt.Errorf("postgres/spend: run total: %w", err)
	}
	first, next := spend.Month(at)
	err = r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_nano_usd) FILTER (WHERE day = $1 AND schema_id = $2), 0)::BIGINT,
			COALESCE(SUM(cost_nano_usd) FILTER (WHERE schema_id = $2), 0)::BIGINT,
			COALESCE(SUM(cost_nano_usd) FILTER (WHERE day = $1), 0)::BIGINT,
			COALESCE(SUM(cost_nano_usd), 0)::BIGINT
		FROM ai_daily_spend WHERE day >= $3 AND day < $4
	`, spend.Day(at), schemaID, first, next).Scan(&t.SchemaDay, &t.SchemaMonth, &t.Day, &t.Month)
	if err != nil {
		return spend.Totals{}, fmt.Errorf("postgres/spend: totals: %w", err)
	}
	return t, nil
}
