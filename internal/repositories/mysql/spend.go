package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
)

// SpendRepository is a MySQL-backed SpendRepository (ADR-0058).
type SpendRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.SpendRepository = (*SpendRepository)(nil)

// NewSpendRepository creates a new MySQL-backed SpendRepository.
func NewSpendRepository(db *sql.DB) *SpendRepository {
	return &SpendRepository{db: db}
}

// Add records a charge on its run and on its schema's day.
func (r *SpendRepository) Add(c spend.Charge) error {
	ctx := context.Background()
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		if c.WorkflowID != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO ai_run_spend (workflow_id, cost_nano_usd) VALUES (?, ?) AS new
				ON DUPLICATE KEY UPDATE cost_nano_usd = ai_run_spend.cost_nano_usd + new.cost_nano_usd
			`, c.WorkflowID, int64(c.Cost)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO ai_daily_spend (day, schema_id, cost_nano_usd) VALUES (?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE cost_nano_usd = ai_daily_spend.cost_nano_usd + new.cost_nano_usd
		`, spend.Day(c.At).Format(time.DateOnly), c.SchemaID, int64(c.Cost))
		return err
	})
	if err != nil {
		return fmt.Errorf("mysql/spend: add: %w", err)
	}
	return nil
}

// Totals returns what was spent in the day and month of at.
func (r *SpendRepository) Totals(workflowID, schemaID string, at time.Time) (spend.Totals, error) {
	ctx := context.Background()
	var t spend.Totals
	err := r.db.QueryRowContext(ctx, `SELECT cost_nano_usd FROM ai_run_spend WHERE workflow_id = ?`, workflowID).Scan(&t.Run)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return spend.Totals{}, fmt.Errorf("mysql/spend: run total: %w", err)
	}
	today := spend.Day(at).Format(time.DateOnly)
	first, next := spend.Month(at)
	err = r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(IF(day = ? AND schema_id = ?, cost_nano_usd, 0)), 0),
			COALESCE(SUM(IF(schema_id = ?, cost_nano_usd, 0)), 0),
			COALESCE(SUM(IF(day = ?, cost_nano_usd, 0)), 0),
			COALESCE(SUM(cost_nano_usd), 0)
		FROM ai_daily_spend WHERE day >= ? AND day < ?
	`, today, schemaID, schemaID, today, first.Format(time.DateOnly), next.Format(time.DateOnly)).
		Scan(&t.SchemaDay, &t.SchemaMonth, &t.Day, &t.Month)
	if err != nil {
		return spend.Totals{}, fmt.Errorf("mysql/spend: totals: %w", err)
	}
	return t, nil
}
