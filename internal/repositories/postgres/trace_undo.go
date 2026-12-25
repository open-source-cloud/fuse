package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// storeUndo writes the payloads of the undo of a step.
func storeUndo(batch *repositories.PayloadBatch, workflowID string, undo *workflow.StepUndoTrace) (refs traceRefs, err error) {
	if undo == nil {
		return refs, nil
	}
	if undo.Input != nil {
		if refs.input, err = batch.Add(traceObjectKey(workflowID, undo.ExecID, "input.json"), undo.Input); err != nil {
			return refs, err
		}
	}
	if undo.Output != nil {
		refs.output, err = batch.Add(traceObjectKey(workflowID, undo.ExecID, "output.json"), undo.Output)
	}
	return refs, err
}

func insertUndo(ctx context.Context, tx pgx.Tx, workflowID, stepExecID string, undo *workflow.StepUndoTrace, refs traceRefs) error {
	if undo == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO execution_trace_undos (
			workflow_id, step_exec_id, exec_id, function_ref, status,
			started_at, completed_at, duration, input_ref, output_ref, attempt, error
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`,
		workflowID, stepExecID, nullIfEmpty(undo.ExecID), undo.Function, string(undo.Status),
		undo.StartedAt, undo.CompletedAt, undo.Duration, refs.input, refs.output, undo.Attempt, undo.Error,
	)
	if err != nil {
		return fmt.Errorf("postgres/trace: insert undo of step %s: %w", stepExecID, err)
	}
	return nil
}

// loadUndos fills in how the steps of a trace were undone.
func (r *TraceRepository) loadUndos(ctx context.Context, workflowID string, steps []workflow.ExecutionStepTrace) error {
	byStep := make(map[string]*workflow.ExecutionStepTrace, len(steps))
	for i := range steps {
		byStep[steps[i].ExecID] = &steps[i]
	}
	rows, err := r.pool.Query(ctx, `
		SELECT step_exec_id, COALESCE(exec_id, ''), function_ref, status, started_at, completed_at,
		       duration, input_ref, output_ref, attempt, error
		FROM execution_trace_undos
		WHERE workflow_id = $1
	`, workflowID)
	if err != nil {
		return fmt.Errorf("postgres/trace: load undos: %w", err)
	}
	defer rows.Close()

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(repositories.ObjectStoreParallelism)
	for rows.Next() {
		var stepExecID string
		var undo workflow.StepUndoTrace
		var refs traceRefs
		if err := rows.Scan(
			&stepExecID, &undo.ExecID, &undo.Function, &undo.Status, &undo.StartedAt, &undo.CompletedAt,
			&undo.Duration, &refs.input, &refs.output, &undo.Attempt, &undo.Error,
		); err != nil {
			return fmt.Errorf("postgres/trace: scan undo: %w", err)
		}
		step := byStep[stepExecID]
		if step == nil {
			continue
		}
		step.Undo = &undo
		if refs.input != nil {
			g.Go(func() error { return r.stepPayload(gctx, *refs.input, &undo.Input) })
		}
		if refs.output != nil {
			g.Go(func() error { return r.stepPayload(gctx, *refs.output, &undo.Output) })
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("postgres/trace: undos: %w", err)
	}
	if err := g.Wait(); err != nil {
		return fmt.Errorf("postgres/trace: fetch undo payloads: %w", err)
	}
	return nil
}
