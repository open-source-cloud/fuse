package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// TraceRepository implements TraceRepository backed by MySQL + ObjectStore.
type TraceRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
	opts  repositories.StoreOptions
}

// NewTraceRepository creates a new MySQL-backed TraceRepository.
func NewTraceRepository(db *sql.DB, store objectstore.ObjectStore, opts ...repositories.StoreOption) repositories.TraceRepository {
	return &TraceRepository{db: db, store: store, opts: repositories.NewStoreOptions(opts)}
}

const traceColumns = `workflow_id, schema_id, status, triggered_at, completed_at, duration, error`

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// Save persists or updates the header of a trace. Its steps are in the journal (ADR-0102).
func (r *TraceRepository) Save(trace *workflow.ExecutionTrace) error {
	err := saveWrite(r.db, r.opts, repositories.Write{{Into: saveTraces, Values: []any{
		trace.WorkflowID, trace.SchemaID, trace.Status.String(), trace.TriggeredAt.UTC(), utcPtr(trace.CompletedAt), trace.Duration, repositories.StoredTraceError(trace.Error),
	}}})
	if err != nil {
		return fmt.Errorf("mysql/trace: save: %w", err)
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

	if t.Steps, err = r.steps(workflowID); err != nil {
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
		if t.Steps, err = r.steps(t.WorkflowID); err != nil {
			return nil, err
		}
	}
	return &repositories.TraceQueryResult{Traces: traces, Total: total}, nil
}

// Delete removes a trace. The steps that an older version stored cascade.
func (r *TraceRepository) Delete(workflowID string) error {
	ctx := context.Background()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM execution_traces WHERE workflow_id = ?`, workflowID); err != nil {
		return fmt.Errorf("mysql/trace: delete: %w", err)
	}
	return nil
}

// steps builds the steps of a trace from the journal. Versions before ADR-0102 stored them in tables of
// their own too.
func (r *TraceRepository) steps(workflowID string) ([]workflow.ExecutionStepTrace, error) {
	journal := &JournalRepository{db: r.db, store: r.store}
	entries, err := journal.load(workflowID, repositories.LoadJournalPayloadsLeft)
	if err != nil {
		return nil, fmt.Errorf("mysql/trace: steps from the journal: %w", err)
	}
	return workflow.BuildTrace(workflowID, "", entries).Steps, nil
}
