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

// Add records a charge on its run, on its schema's day and on the day of each value the run keeps.
func (r *SpendRepository) Add(c spend.Charge) error {
	ctx := context.Background()
	unpriced := 0
	if c.Unpriced {
		unpriced = 1
	}
	day := spend.Day(c.At).Format(time.DateOnly)
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		if c.WorkflowID != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO ai_run_spend (workflow_id, cost_nano_usd, unpriced_calls) VALUES (?, ?, ?) AS new
				ON DUPLICATE KEY UPDATE cost_nano_usd = ai_run_spend.cost_nano_usd + new.cost_nano_usd,
					unpriced_calls = ai_run_spend.unpriced_calls + new.unpriced_calls
			`, c.WorkflowID, int64(c.Cost), unpriced); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO ai_daily_spend (day, schema_id, cost_nano_usd, unpriced_calls) VALUES (?, ?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE cost_nano_usd = ai_daily_spend.cost_nano_usd + new.cost_nano_usd,
				unpriced_calls = ai_daily_spend.unpriced_calls + new.unpriced_calls
		`, day, c.SchemaID, int64(c.Cost), unpriced); err != nil {
			return err
		}
		if c.WorkflowID == "" {
			return nil
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO ai_daily_metadata_spend (day, schema_id, name, value, cost_nano_usd, unpriced_calls)
			SELECT * FROM (
				SELECT ? AS day, ? AS schema_id, name, value, ? AS cost, ? AS unpriced
				FROM run_metadata WHERE workflow_id = ?
			) AS new
			ON DUPLICATE KEY UPDATE cost_nano_usd = cost_nano_usd + new.cost, unpriced_calls = unpriced_calls + new.unpriced
		`, day, c.SchemaID, int64(c.Cost), unpriced, c.WorkflowID)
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

// RunSpend returns what a run spent.
func (r *SpendRepository) RunSpend(workflowID string) (spend.Amount, error) {
	var a spend.Amount
	err := r.db.QueryRowContext(context.Background(), `
		SELECT cost_nano_usd, unpriced_calls FROM ai_run_spend WHERE workflow_id = ?
	`, workflowID).Scan(&a.Cost, &a.Unpriced)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return spend.Amount{}, fmt.Errorf("mysql/spend: run: %w", err)
	}
	return a, nil
}

// Report adds up what was spent in a period.
func (r *SpendRepository) Report(q spend.ReportQuery) (spend.Report, error) {
	ctx := context.Background()
	table, where := "ai_daily_spend", "day >= ? AND day < ?"
	args := []any{q.From.Format(time.DateOnly), q.Until.Format(time.DateOnly)}
	if q.SchemaID != "" {
		where, args = where+" AND schema_id = ?", append(args, q.SchemaID)
	}
	if q.MetadataName != "" {
		table, where = "ai_daily_metadata_spend", where+" AND name = ? AND value = ?"
		args = append(args, q.MetadataName, q.MetadataValue)
	}
	var report spend.Report
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_nano_usd), 0), COALESCE(SUM(unpriced_calls), 0) FROM `+table+` WHERE `+where,
		args...).Scan(&report.Total.Cost, &report.Total.Unpriced)
	if err != nil {
		return spend.Report{}, fmt.Errorf("mysql/spend: report total: %w", err)
	}

	key, order := "schema_id", "cost DESC, group_key"
	switch q.GroupBy {
	case spend.ByDay:
		key, order = "DATE_FORMAT(day, '%Y-%m-%d')", "group_key"
	case spend.ByMetadata:
		table, key, where, args = "ai_daily_metadata_spend", "value", where+" AND name = ?", append(args, q.GroupName)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+key+` AS group_key, SUM(cost_nano_usd) AS cost, SUM(unpriced_calls)
		FROM `+table+` WHERE `+where+` GROUP BY group_key ORDER BY `+order+` LIMIT ?`,
		append(args, q.Limit+1)...)
	if err != nil {
		return spend.Report{}, fmt.Errorf("mysql/spend: report: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var g spend.Group
		if err := rows.Scan(&g.Key, &g.Cost, &g.Unpriced); err != nil {
			return spend.Report{}, fmt.Errorf("mysql/spend: scan report: %w", err)
		}
		report.Groups = append(report.Groups, g)
	}
	report.Cut(q.Limit)
	return report, rows.Err()
}
