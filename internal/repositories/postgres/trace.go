package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// TraceRepository implements TraceRepository backed by PostgreSQL + ObjectStore.
type TraceRepository struct {
	pool  *pgxpool.Pool
	store objectstore.ObjectStore
	opts  repositories.StoreOptions
}

// NewTraceRepository creates a new PostgreSQL-backed TraceRepository.
func NewTraceRepository(pool *pgxpool.Pool, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.TraceRepository {
	return &TraceRepository{pool: pool, store: store, opts: repositories.NewStoreOptions(opts)}
}

// Save persists or updates the header of a trace. Its steps are in the journal (ADR-0102).
func (r *TraceRepository) Save(trace *workflow.ExecutionTrace) error {
	err := saveWrite(r.pool, r.opts, repositories.Write{{Into: saveTraces, Values: []any{
		trace.WorkflowID, trace.SchemaID, trace.Status.String(), trace.TriggeredAt, trace.CompletedAt, trace.Duration, repositories.StoredTraceError(trace.Error),
	}}})
	if err != nil {
		return fmt.Errorf("postgres/trace: save: %w", err)
	}
	return nil
}

// FindByWorkflowID retrieves the trace for a specific workflow execution.
func (r *TraceRepository) FindByWorkflowID(workflowID string) (*workflow.ExecutionTrace, error) {
	ctx := context.Background()

	// Fetch header
	row := r.pool.QueryRow(ctx, `
		SELECT workflow_id, schema_id, status::TEXT, triggered_at, completed_at,
		       duration, error
		FROM execution_traces
		WHERE workflow_id = $1
	`, workflowID)

	var t workflow.ExecutionTrace
	var statusStr string
	err := row.Scan(
		&t.WorkflowID, &t.SchemaID, &statusStr,
		&t.TriggeredAt, &t.CompletedAt,
		&t.Duration, &t.Error,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, repositories.ErrTraceNotFound
		}
		return nil, fmt.Errorf("postgres/trace: find header: %w", err)
	}
	t.Status = workflow.State(statusStr)

	// Fetch steps
	steps, err := r.steps(workflowID)
	if err != nil {
		return nil, err
	}
	t.Steps = steps

	return &t, nil
}

// FindBySchemaID retrieves traces for all executions of a schema with filtering and pagination.
func (r *TraceRepository) FindBySchemaID(schemaID string, opts repositories.TraceQueryOpts) (*repositories.TraceQueryResult, error) {
	ctx := context.Background()

	// Build WHERE clause
	where := `WHERE schema_id = $1`
	args := []any{schemaID}
	idx := 2

	if opts.Status != nil {
		where += fmt.Sprintf(` AND status = $%d::workflow_state`, idx)
		args = append(args, *opts.Status)
		idx++
	}
	if opts.Since != nil {
		where += fmt.Sprintf(` AND triggered_at >= $%d`, idx)
		args = append(args, *opts.Since)
		idx++
	}

	// Count
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM execution_traces `+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("postgres/trace: count: %w", err)
	}

	if total == 0 {
		return &repositories.TraceQueryResult{Traces: []*workflow.ExecutionTrace{}, Total: 0}, nil
	}

	// Fetch paginated headers
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := max(opts.Offset, 0)

	query := fmt.Sprintf(`
		SELECT workflow_id, schema_id, status::TEXT, triggered_at, completed_at,
		       duration, error
		FROM execution_traces %s
		ORDER BY triggered_at DESC
		LIMIT $%d OFFSET $%d
	`, where, idx, idx+1)
	args = append(args, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/trace: find by schema: %w", err)
	}
	defer rows.Close()

	var traces []*workflow.ExecutionTrace
	for rows.Next() {
		var t workflow.ExecutionTrace
		var statusStr string
		if scanErr := rows.Scan(
			&t.WorkflowID, &t.SchemaID, &statusStr,
			&t.TriggeredAt, &t.CompletedAt,
			&t.Duration, &t.Error,
		); scanErr != nil {
			return nil, fmt.Errorf("postgres/trace: scan: %w", scanErr)
		}
		t.Status = workflow.State(statusStr)
		traces = append(traces, &t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/trace: rows: %w", err)
	}

	// Load steps for each trace
	for _, t := range traces {
		steps, loadErr := r.steps(t.WorkflowID)
		if loadErr != nil {
			return nil, loadErr
		}
		t.Steps = steps
	}

	if traces == nil {
		traces = []*workflow.ExecutionTrace{}
	}

	return &repositories.TraceQueryResult{Traces: traces, Total: total}, nil
}

// Delete removes a trace. The steps that an older version stored cascade.
func (r *TraceRepository) Delete(workflowID string) error {
	ctx := context.Background()
	_, err := r.pool.Exec(ctx, `DELETE FROM execution_traces WHERE workflow_id = $1`, workflowID)
	if err != nil {
		return fmt.Errorf("postgres/trace: delete: %w", err)
	}
	return nil
}

// steps builds the steps of a trace from the journal. Versions before ADR-0102 stored them in tables of
// their own too.
func (r *TraceRepository) steps(workflowID string) ([]workflow.ExecutionStepTrace, error) {
	journal := &JournalRepository{pool: r.pool, store: r.store}
	entries, err := journal.load(workflowID, repositories.LoadJournalPayloadsLeft)
	if err != nil {
		return nil, fmt.Errorf("postgres/trace: steps from the journal: %w", err)
	}
	return workflow.BuildTrace(workflowID, "", entries).Steps, nil
}
