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

// Add records a charge on its run, on its schema's day and on the day of each value the run keeps.
func (r *SpendRepository) Add(c spend.Charge) error {
	ctx := context.Background()
	unpriced := 0
	if c.Unpriced {
		unpriced = 1
	}
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if c.WorkflowID != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ai_run_spend (workflow_id, cost_nano_usd, unpriced_calls) VALUES ($1, $2, $3)
				ON CONFLICT (workflow_id) DO UPDATE
					SET cost_nano_usd = ai_run_spend.cost_nano_usd + EXCLUDED.cost_nano_usd,
						unpriced_calls = ai_run_spend.unpriced_calls + EXCLUDED.unpriced_calls
			`, c.WorkflowID, int64(c.Cost), unpriced); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ai_daily_spend (day, schema_id, cost_nano_usd, unpriced_calls) VALUES ($1, $2, $3, $4)
			ON CONFLICT (day, schema_id) DO UPDATE
				SET cost_nano_usd = ai_daily_spend.cost_nano_usd + EXCLUDED.cost_nano_usd,
					unpriced_calls = ai_daily_spend.unpriced_calls + EXCLUDED.unpriced_calls
		`, spend.Day(c.At), c.SchemaID, int64(c.Cost), unpriced); err != nil {
			return err
		}
		if c.WorkflowID == "" {
			return nil
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO ai_daily_metadata_spend (day, schema_id, name, value, cost_nano_usd, unpriced_calls)
			SELECT $1::DATE, $2, name, value, $3::BIGINT, $4::BIGINT FROM run_metadata WHERE workflow_id = $5
			ON CONFLICT (day, schema_id, name, value) DO UPDATE
				SET cost_nano_usd = ai_daily_metadata_spend.cost_nano_usd + EXCLUDED.cost_nano_usd,
					unpriced_calls = ai_daily_metadata_spend.unpriced_calls + EXCLUDED.unpriced_calls
		`, spend.Day(c.At), c.SchemaID, int64(c.Cost), unpriced, c.WorkflowID)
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

// RunSpend returns what a run spent.
func (r *SpendRepository) RunSpend(workflowID string) (spend.Amount, error) {
	var a spend.Amount
	err := r.pool.QueryRow(context.Background(), `
		SELECT cost_nano_usd, unpriced_calls FROM ai_run_spend WHERE workflow_id = $1
	`, workflowID).Scan(&a.Cost, &a.Unpriced)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return spend.Amount{}, fmt.Errorf("postgres/spend: run: %w", err)
	}
	return a, nil
}

// Report adds up what was spent in a period.
func (r *SpendRepository) Report(q spend.ReportQuery) (spend.Report, error) {
	ctx := context.Background()
	table, where, args := "ai_daily_spend", "day >= $1 AND day < $2", []any{q.From, q.Until}
	filter := func(column, value string) {
		args = append(args, value)
		where += fmt.Sprintf(" AND %s = $%d", column, len(args))
	}
	if q.SchemaID != "" {
		filter("schema_id", q.SchemaID)
	}
	if q.MetadataName != "" {
		table = "ai_daily_metadata_spend"
		filter("name", q.MetadataName)
		filter("value", q.MetadataValue)
	}
	var report spend.Report
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_nano_usd), 0)::BIGINT, COALESCE(SUM(unpriced_calls), 0)::BIGINT FROM `+table+` WHERE `+where,
		args...).Scan(&report.Total.Cost, &report.Total.Unpriced)
	if err != nil {
		return spend.Report{}, fmt.Errorf("postgres/spend: report total: %w", err)
	}

	key, order := "schema_id", "cost DESC, group_key"
	switch q.GroupBy {
	case spend.ByDay:
		key, order = "to_char(day, 'YYYY-MM-DD')", "group_key"
	case spend.ByMetadata:
		table, key = "ai_daily_metadata_spend", "value"
		filter("name", q.GroupName)
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT %s AS group_key, SUM(cost_nano_usd)::BIGINT AS cost, SUM(unpriced_calls)::BIGINT
		FROM %s WHERE %s GROUP BY group_key ORDER BY %s LIMIT $%d`, key, table, where, order, len(args)+1),
		append(args, q.Limit+1)...)
	if err != nil {
		return spend.Report{}, fmt.Errorf("postgres/spend: report: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var g spend.Group
		if err := rows.Scan(&g.Key, &g.Cost, &g.Unpriced); err != nil {
			return spend.Report{}, fmt.Errorf("postgres/spend: scan report: %w", err)
		}
		report.Groups = append(report.Groups, g)
	}
	report.Cut(q.Limit)
	return report, rows.Err()
}
