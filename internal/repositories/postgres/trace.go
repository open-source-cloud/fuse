package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/rs/zerolog/log"
)

// TraceRepository implements TraceRepository backed by PostgreSQL + ObjectStore.
type TraceRepository struct {
	pool  *pgxpool.Pool
	store objectstore.ObjectStore
}

// NewTraceRepository creates a new PostgreSQL-backed TraceRepository.
func NewTraceRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.TraceRepository {
	return &TraceRepository{pool: pool, store: store}
}

func traceObjectKey(workflowID, execID, suffix string) string {
	return fmt.Sprintf("workflows/%s/trace/%s/%s", workflowID, execID, suffix)
}

// Save persists or updates a workflow execution trace.
func (r *TraceRepository) Save(trace *workflow.ExecutionTrace) error {
	ctx := context.Background()

	refs, err := r.storeSteps(ctx, trace)
	if err != nil {
		return fmt.Errorf("postgres/trace: store payloads: %w", err)
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres/trace: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Upsert the trace header
	_, err = tx.Exec(ctx, `
		INSERT INTO execution_traces (
			workflow_id, schema_id, status, triggered_at, completed_at,
			duration, error, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
		ON CONFLICT (workflow_id) DO UPDATE SET
			status       = EXCLUDED.status,
			completed_at = EXCLUDED.completed_at,
			duration     = EXCLUDED.duration,
			error        = EXCLUDED.error,
			updated_at   = NOW()
	`,
		trace.WorkflowID, trace.SchemaID, trace.Status.String(),
		trace.TriggeredAt, trace.CompletedAt,
		trace.Duration, repositories.StoredTraceError(trace.Error),
	)
	if err != nil {
		return fmt.Errorf("postgres/trace: upsert header: %w", err)
	}

	// Delete existing steps (full replace on each save)
	if _, err = tx.Exec(ctx, `DELETE FROM execution_trace_undos WHERE workflow_id = $1`, trace.WorkflowID); err != nil {
		return fmt.Errorf("postgres/trace: delete undos: %w", err)
	}
	_, err = tx.Exec(ctx, `DELETE FROM execution_trace_steps WHERE workflow_id = $1`, trace.WorkflowID)
	if err != nil {
		return fmt.Errorf("postgres/trace: delete steps: %w", err)
	}

	for i, step := range trace.Steps {
		_, err = tx.Exec(ctx, `
			INSERT INTO execution_trace_steps (
				workflow_id, exec_id, thread_id, function_node_id,
				started_at, completed_at, duration, input_ref, output_ref,
				status, attempt, error
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		`,
			trace.WorkflowID, step.ExecID, safeUint16ToInt16(step.ThreadID),
			step.FunctionNodeID, step.StartedAt, step.CompletedAt,
			step.Duration, refs[i].input, refs[i].output,
			step.Status, step.Attempt, repositories.StoredTraceError(step.Error),
		)
		if err != nil {
			return fmt.Errorf("postgres/trace: insert step %s: %w", step.ExecID, err)
		}
		if err := insertUndo(ctx, tx, trace.WorkflowID, step.ExecID, step.Undo, *refs[i].undo); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// traceRefs are the object store keys of a step's payloads, nil for the ones it does not have.
type traceRefs struct {
	input, output *string
	undo          *traceRefs // of the undo of the step
}

func (r *TraceRepository) storeSteps(ctx context.Context, trace *workflow.ExecutionTrace) ([]traceRefs, error) {
	refs := make([]traceRefs, len(trace.Steps))
	batch := repositories.NewPayloadBatch(r.store)
	for i, step := range trace.Steps {
		var err error
		if step.Input != nil {
			if refs[i].input, err = batch.Add(traceObjectKey(trace.WorkflowID, step.ExecID, "input.json"), step.Input); err != nil {
				return nil, err
			}
		}
		if step.Output != nil {
			if refs[i].output, err = batch.Add(traceObjectKey(trace.WorkflowID, step.ExecID, "output.json"), step.Output); err != nil {
				return nil, err
			}
		}
		undo, err := storeUndo(batch, trace.WorkflowID, step.Undo)
		if err != nil {
			return nil, err
		}
		refs[i].undo = &undo
	}
	return refs, batch.Store(ctx)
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
	steps, err := r.loadSteps(ctx, workflowID)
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
		steps, loadErr := r.loadSteps(ctx, t.WorkflowID)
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

// Delete removes a trace and its steps.
func (r *TraceRepository) Delete(workflowID string) error {
	ctx := context.Background()
	// Steps are cascade-deleted via FK
	_, err := r.pool.Exec(ctx, `DELETE FROM execution_traces WHERE workflow_id = $1`, workflowID)
	if err != nil {
		return fmt.Errorf("postgres/trace: delete: %w", err)
	}
	return nil
}

func (r *TraceRepository) loadSteps(ctx context.Context, workflowID string) ([]workflow.ExecutionStepTrace, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT exec_id, thread_id, function_node_id, started_at, completed_at,
		       duration, input_ref, output_ref, status, attempt, error
		FROM execution_trace_steps
		WHERE workflow_id = $1
		ORDER BY id
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("postgres/trace: load steps: %w", err)
	}
	defer rows.Close()

	var steps []workflow.ExecutionStepTrace
	var refs []traceRefs
	for rows.Next() {
		var s workflow.ExecutionStepTrace
		var threadID int16
		var ref traceRefs

		if scanErr := rows.Scan(
			&s.ExecID, &threadID, &s.FunctionNodeID,
			&s.StartedAt, &s.CompletedAt, &s.Duration,
			&ref.input, &ref.output,
			&s.Status, &s.Attempt, &s.Error,
		); scanErr != nil {
			return nil, fmt.Errorf("postgres/trace: scan step: %w", scanErr)
		}
		s.ThreadID = safeInt16ToUint16(threadID)
		steps = append(steps, s)
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/trace: steps: %w", err)
	}
	if len(steps) == 0 {
		return r.stepsFromJournal(workflowID)
	}
	if err := r.loadStepPayloads(ctx, steps, refs); err != nil {
		return nil, err
	}
	return steps, r.loadUndos(ctx, workflowID, steps)
}

// stepsFromJournal builds the steps of a trace that was saved without them: the journal has the same
// data (ADR-0102).
func (r *TraceRepository) stepsFromJournal(workflowID string) ([]workflow.ExecutionStepTrace, error) {
	journal := &JournalRepository{pool: r.pool, store: r.store}
	entries, err := journal.load(workflowID, repositories.LoadJournalPayloadsLeft)
	if err != nil {
		return nil, fmt.Errorf("postgres/trace: steps from the journal: %w", err)
	}
	return workflow.BuildTrace(workflowID, "", entries).Steps, nil
}

// loadStepPayloads fills the inputs and outputs of steps, reading several at once.
func (r *TraceRepository) loadStepPayloads(ctx context.Context, steps []workflow.ExecutionStepTrace, refs []traceRefs) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(repositories.ObjectStoreParallelism)
	for i, ref := range refs {
		if ref.input != nil {
			g.Go(func() error {
				if err := r.stepPayload(gctx, *ref.input, &steps[i].Input); err != nil {
					return fmt.Errorf("postgres/trace: fetch step input: %w", err)
				}
				return nil
			})
		}
		if ref.output != nil {
			g.Go(func() error {
				if err := r.stepPayload(gctx, *ref.output, &steps[i].Output); err != nil {
					return fmt.Errorf("postgres/trace: fetch step output: %w", err)
				}
				return nil
			})
		}
	}
	return g.Wait()
}

func (r *TraceRepository) getJSON(ctx context.Context, key string, dst any) error {
	data, err := r.store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("get %q: %w", key, err)
	}
	return json.Unmarshal(data, dst)
}

// stepPayload reads the input or output of a step. One that is gone from the object store stays
// empty, so the rest of the trace can still be read.
func (r *TraceRepository) stepPayload(ctx context.Context, key string, dst any) error {
	err := r.getJSON(ctx, key, dst)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		log.Warn().Err(err).Msg("trace step shown without a payload that is missing")
		return nil
	}
	return err
}
