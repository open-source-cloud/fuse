package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// TraceRepository implements TraceRepository backed by MySQL + ObjectStore.
type TraceRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
}

// NewTraceRepository creates a new MySQL-backed TraceRepository.
func NewTraceRepository(db *sql.DB, store objectstore.ObjectStore) repositories.TraceRepository {
	return &TraceRepository{db: db, store: store}
}

func traceObjectKey(workflowID, execID, suffix string) string {
	return fmt.Sprintf("workflows/%s/trace/%s/%s", workflowID, execID, suffix)
}

const traceColumns = `workflow_id, schema_id, status, triggered_at, completed_at, duration, error`

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// Save persists or updates a workflow execution trace.
func (r *TraceRepository) Save(trace *workflow.ExecutionTrace) error {
	ctx := context.Background()

	refs, err := r.storeSteps(ctx, trace)
	if err != nil {
		return fmt.Errorf("mysql/trace: store payloads: %w", err)
	}

	return withTx(ctx, r.db, func(tx *sql.Tx) error {
		var err error

		_, err = tx.ExecContext(ctx, `
			INSERT INTO execution_traces (
				workflow_id, schema_id, status, triggered_at, completed_at,
				duration, error, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, NOW(6)) AS new
			ON DUPLICATE KEY UPDATE
				status       = new.status,
				completed_at = new.completed_at,
				duration     = new.duration,
				error        = new.error,
				updated_at   = NOW(6)
		`,
			trace.WorkflowID, trace.SchemaID, trace.Status.String(),
			trace.TriggeredAt.UTC(), utcPtr(trace.CompletedAt),
			trace.Duration, repositories.StoredTraceError(trace.Error),
		)
		if err != nil {
			return fmt.Errorf("mysql/trace: upsert header: %w", err)
		}

		// Full replace of the steps on each save.
		if _, err = tx.ExecContext(ctx, `DELETE FROM execution_trace_undos WHERE workflow_id = ?`, trace.WorkflowID); err != nil {
			return fmt.Errorf("mysql/trace: delete undos: %w", err)
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM execution_trace_steps WHERE workflow_id = ?`, trace.WorkflowID); err != nil {
			return fmt.Errorf("mysql/trace: delete steps: %w", err)
		}

		for i, step := range trace.Steps {
			if err := insertStep(ctx, tx, trace.WorkflowID, step, refs[i]); err != nil {
				return err
			}
			if err := insertUndo(ctx, tx, trace.WorkflowID, step.ExecID, step.Undo, *refs[i].undo); err != nil {
				return err
			}
		}
		return nil
	})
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

func insertStep(ctx context.Context, tx *sql.Tx, workflowID string, step workflow.ExecutionStepTrace, refs traceRefs) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO execution_trace_steps (
			workflow_id, exec_id, thread_id, function_node_id,
			started_at, completed_at, duration, input_ref, output_ref,
			status, attempt, error
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		workflowID, step.ExecID, step.ThreadID, step.FunctionNodeID,
		step.StartedAt.UTC(), utcPtr(step.CompletedAt), step.Duration,
		refs.input, refs.output, step.Status, step.Attempt, repositories.StoredTraceError(step.Error),
	)
	if err != nil {
		return fmt.Errorf("mysql/trace: insert step %s: %w", step.ExecID, err)
	}
	return nil
}

func scanTrace(row rowScanner) (*workflow.ExecutionTrace, error) {
	var t workflow.ExecutionTrace
	var status string
	if err := row.Scan(&t.WorkflowID, &t.SchemaID, &status, &t.TriggeredAt, &t.CompletedAt, &t.Duration, &t.Error); err != nil {
		return nil, err
	}
	t.Status = workflow.State(status)
	return &t, nil
}

// FindByWorkflowID retrieves the trace for a specific workflow execution.
func (r *TraceRepository) FindByWorkflowID(workflowID string) (*workflow.ExecutionTrace, error) {
	ctx := context.Background()

	t, err := scanTrace(r.db.QueryRowContext(ctx,
		`SELECT `+traceColumns+` FROM execution_traces WHERE workflow_id = ?`, workflowID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrTraceNotFound
		}
		return nil, fmt.Errorf("mysql/trace: find header: %w", err)
	}

	if t.Steps, err = r.loadSteps(ctx, workflowID); err != nil {
		return nil, err
	}
	return t, nil
}

// FindBySchemaID retrieves traces for all executions of a schema with filtering and pagination.
func (r *TraceRepository) FindBySchemaID(schemaID string, opts repositories.TraceQueryOpts) (*repositories.TraceQueryResult, error) {
	ctx := context.Background()

	conds := []string{"schema_id = ?"}
	args := []any{schemaID}
	if opts.Status != nil {
		conds = append(conds, "status = ?")
		args = append(args, *opts.Status)
	}
	if opts.Since != nil {
		conds = append(conds, "triggered_at >= ?")
		args = append(args, opts.Since.UTC())
	}
	where := "WHERE " + strings.Join(conds, " AND ")

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM execution_traces `+where, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("mysql/trace: count: %w", err)
	}
	if total == 0 {
		return &repositories.TraceQueryResult{Traces: []*workflow.ExecutionTrace{}, Total: 0}, nil
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := max(opts.Offset, 0)

	//nolint:gosec // only "?" placeholders and fixed SQL are concatenated; values are bound as args
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+traceColumns+`
		FROM execution_traces `+where+`
		ORDER BY triggered_at DESC
		LIMIT ? OFFSET ?
	`, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("mysql/trace: find by schema: %w", err)
	}
	traces := []*workflow.ExecutionTrace{}
	for rows.Next() {
		t, scanErr := scanTrace(rows)
		if scanErr != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("mysql/trace: scan: %w", scanErr)
		}
		traces = append(traces, t)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/trace: rows: %w", err)
	}

	for _, t := range traces {
		if t.Steps, err = r.loadSteps(ctx, t.WorkflowID); err != nil {
			return nil, err
		}
	}
	return &repositories.TraceQueryResult{Traces: traces, Total: total}, nil
}

// Delete removes a trace; its steps cascade.
func (r *TraceRepository) Delete(workflowID string) error {
	ctx := context.Background()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM execution_traces WHERE workflow_id = ?`, workflowID); err != nil {
		return fmt.Errorf("mysql/trace: delete: %w", err)
	}
	return nil
}

func (r *TraceRepository) loadSteps(ctx context.Context, workflowID string) ([]workflow.ExecutionStepTrace, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT exec_id, thread_id, function_node_id, started_at, completed_at,
		       duration, input_ref, output_ref, status, attempt, error
		FROM execution_trace_steps
		WHERE workflow_id = ?
		ORDER BY id
	`, workflowID)
	if err != nil {
		return nil, fmt.Errorf("mysql/trace: load steps: %w", err)
	}
	defer func() { _ = rows.Close() }()

	steps := []workflow.ExecutionStepTrace{}
	var refs []traceRefs
	for rows.Next() {
		var s workflow.ExecutionStepTrace
		var ref traceRefs
		if err := rows.Scan(
			&s.ExecID, &s.ThreadID, &s.FunctionNodeID,
			&s.StartedAt, &s.CompletedAt, &s.Duration,
			&ref.input, &ref.output,
			&s.Status, &s.Attempt, &s.Error,
		); err != nil {
			return nil, fmt.Errorf("mysql/trace: scan step: %w", err)
		}
		steps = append(steps, s)
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mysql/trace: steps: %w", err)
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
	journal := &JournalRepository{db: r.db, store: r.store}
	entries, err := journal.load(workflowID, repositories.LoadJournalPayloadsLeft)
	if err != nil {
		return nil, fmt.Errorf("mysql/trace: steps from the journal: %w", err)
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
					return fmt.Errorf("mysql/trace: fetch step input: %w", err)
				}
				return nil
			})
		}
		if ref.output != nil {
			g.Go(func() error {
				if err := r.stepPayload(gctx, *ref.output, &steps[i].Output); err != nil {
					return fmt.Errorf("mysql/trace: fetch step output: %w", err)
				}
				return nil
			})
		}
	}
	return g.Wait()
}

// stepPayload reads the input or output of a step. One that is gone from the object store stays
// empty, so the rest of the trace can still be read.
func (r *TraceRepository) stepPayload(ctx context.Context, key string, dst any) error {
	err := getJSON(ctx, r.store, key, dst)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		log.Warn().Err(err).Msg("trace step shown without a payload that is missing")
		return nil
	}
	return err
}
