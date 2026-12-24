package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// ReplayRepository implements ReplayRepository backed by PostgreSQL + ObjectStore.
type ReplayRepository struct {
	pool    *pgxpool.Pool
	store   objectstore.ObjectStore
	journal *JournalRepository
}

// NewReplayRepository creates a new PostgreSQL-backed ReplayRepository.
func NewReplayRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.ReplayRepository {
	return &ReplayRepository{pool: pool, store: store, journal: &JournalRepository{pool: pool, store: store}}
}

// Create saves a new execution with the journal it starts from.
func (r *ReplayRepository) Create(wf *workflow.Workflow, sourceID string, schemaVersion int, entries []workflow.JournalEntry) error {
	ctx := context.Background()
	id := wf.ID().String()
	version := versionOrNil(schemaVersion)
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO workflows (workflow_id, schema_id, schema_version, state, environment, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
			ON CONFLICT (workflow_id) DO NOTHING
		`, id, wf.Schema().ID, version, wf.State().String(), wf.Environment())
		if err != nil {
			return fmt.Errorf("postgres/replay: create workflow: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return repositories.ErrWorkflowExists
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO execution_replays (workflow_id, source_workflow_id) VALUES ($1, $2)`, id, sourceID)
		if err != nil {
			return fmt.Errorf("postgres/replay: create: %w", err)
		}
		// The payloads are stored after the row, which claims the ID: a repeated request must not
		// replace the payloads of the replay that the first one made.
		return r.appendEntries(ctx, tx, id, entries)
	})
}

func (r *ReplayRepository) appendEntries(ctx context.Context, tx pgx.Tx, workflowID string, entries []workflow.JournalEntry) error {
	refs := make([]journalRefs, len(entries))
	batch := repositories.NewPayloadBatch(r.store)
	for i, entry := range entries {
		var err error
		if refs[i], err = addJournalPayloads(batch, workflowID, entry); err != nil {
			return fmt.Errorf("postgres/replay: entry seq=%d: %w", entry.Sequence, err)
		}
	}
	if err := batch.Store(ctx); err != nil {
		return fmt.Errorf("postgres/replay: store payloads: %w", err)
	}
	for i, entry := range entries {
		if err := appendEntry(ctx, tx, workflowID, entry, refs[i]); err != nil {
			return err
		}
	}
	return nil
}

// versionOrNil returns nil for 0, for nullable version columns.
func versionOrNil(version int) *int {
	if version == 0 {
		return nil
	}
	return &version
}

// FindSource returns the execution that a workflow replays, or "".
func (r *ReplayRepository) FindSource(workflowID string) (string, error) {
	var sourceID string
	err := r.pool.QueryRow(context.Background(),
		`SELECT source_workflow_id FROM execution_replays WHERE workflow_id = $1`, workflowID).Scan(&sourceID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("postgres/replay: find source: %w", err)
	}
	return sourceID, nil
}

// SchemaVersion returns the version an execution started with, or 0.
func (r *ReplayRepository) SchemaVersion(workflowID string) (int, error) {
	var version int
	err := r.pool.QueryRow(context.Background(),
		`SELECT COALESCE(schema_version, 0) FROM workflows WHERE workflow_id = $1`, workflowID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, repositories.ErrWorkflowNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("postgres/replay: schema version: %w", err)
	}
	return version, nil
}

// FindSources returns executions to replay, oldest first.
func (r *ReplayRepository) FindSources(filter repositories.ReplaySourceFilter, limit int) ([]string, error) {
	query := `
		SELECT w.workflow_id FROM workflows w
		WHERE w.schema_id = $1
		  AND NOT EXISTS (SELECT 1 FROM sub_workflow_refs s WHERE s.child_workflow_id = w.workflow_id)
		  AND NOT EXISTS (SELECT 1 FROM execution_replays e WHERE e.workflow_id = w.workflow_id)`
	args := []any{filter.SchemaID}
	and := func(condition string, value any) {
		args = append(args, value)
		query += fmt.Sprintf(` AND `+condition, len(args))
	}
	if filter.Status != "" {
		and(`w.state = $%d`, filter.Status)
	} else {
		query += ` AND w.state IN ('finished', 'error', 'cancelled')`
	}
	if !filter.From.IsZero() {
		and(`w.created_at >= $%d`, filter.From)
	}
	if !filter.To.IsZero() {
		and(`w.created_at <= $%d`, filter.To)
	}
	args = append(args, limit)
	rows, err := r.pool.Query(context.Background(), query+fmt.Sprintf(` ORDER BY w.id LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/replay: find sources: %w", err)
	}
	return scanStrings(rows)
}

func scanStrings(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("postgres/replay: scan: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// CreateBatch saves a batch with its executions.
func (r *ReplayRepository) CreateBatch(batch repositories.ReplayBatch, sourceIDs []string) error {
	ctx := context.Background()
	var inputRef *string
	if len(batch.Options.Input) > 0 {
		payloads := repositories.NewPayloadBatch(r.store)
		ref, err := payloads.Add(repositories.ReplayBatchPrefix(batch.ID)+"input.json", batch.Options.Input)
		if err == nil {
			err = payloads.Store(ctx)
		}
		if err != nil {
			return fmt.Errorf("postgres/replay: put input: %w", err)
		}
		inputRef = ref
	}
	version := versionOrNil(batch.SchemaVersion)
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO replay_batches (batch_id, schema_id, schema_version, from_node, from_failed, input_ref, state, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'running', $7)
		`, batch.ID, batch.SchemaID, version, batch.Options.FromNode, batch.Options.FromFailed, inputRef, batch.CreatedAt.UTC())
		if err != nil {
			return fmt.Errorf("postgres/replay: create batch: %w", err)
		}
		for _, nodeID := range batch.Options.KeepResults {
			_, err := tx.Exec(ctx,
				`INSERT INTO replay_batch_kept_steps (batch_id, node_id) VALUES ($1, $2)`, batch.ID, nodeID)
			if err != nil {
				return fmt.Errorf("postgres/replay: create kept step: %w", err)
			}
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"replay_batch_items"},
			[]string{"batch_id", "position", "source_workflow_id"},
			pgx.CopyFromSlice(len(sourceIDs), func(i int) ([]any, error) {
				return []any{batch.ID, i + 1, sourceIDs[i]}, nil
			}))
		if err != nil {
			return fmt.Errorf("postgres/replay: create items: %w", err)
		}
		return nil
	})
}

// FindBatch returns a batch and how many of its items are in each state.
func (r *ReplayRepository) FindBatch(batchID string) (*repositories.ReplayBatch, []repositories.ReplayBatchCount, error) {
	batches, err := r.findBatches(`batch_id = $1`, batchID)
	if err != nil {
		return nil, nil, err
	}
	if len(batches) == 0 {
		return nil, nil, repositories.ErrReplayBatchNotFound
	}
	rows, err := r.pool.Query(context.Background(), `
		SELECT i.state, COALESCE(w.state::text, ''), COUNT(*)
		FROM replay_batch_items i LEFT JOIN workflows w ON w.workflow_id = i.workflow_id
		WHERE i.batch_id = $1
		GROUP BY i.state, w.state
	`, batchID)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres/replay: count items: %w", err)
	}
	defer rows.Close()
	var counts []repositories.ReplayBatchCount
	for rows.Next() {
		var c repositories.ReplayBatchCount
		if err := rows.Scan(&c.State, &c.WorkflowState, &c.Items); err != nil {
			return nil, nil, fmt.Errorf("postgres/replay: scan count: %w", err)
		}
		counts = append(counts, c)
	}
	return &batches[0], counts, rows.Err()
}

// FindRunningBatches returns the batches that did not end.
func (r *ReplayRepository) FindRunningBatches() ([]repositories.ReplayBatch, error) {
	return r.findBatches(`state = 'running'`)
}

func (r *ReplayRepository) findBatches(where string, args ...any) ([]repositories.ReplayBatch, error) {
	ctx := context.Background()
	rows, err := r.pool.Query(ctx, `
		SELECT batch_id, schema_id, COALESCE(schema_version, 0), from_node, from_failed, input_ref, state, created_at, ended_at
		FROM replay_batches WHERE `+where+` ORDER BY id`, args...) //nolint:gosec // where is a constant of this file
	if err != nil {
		return nil, fmt.Errorf("postgres/replay: find batches: %w", err)
	}
	defer rows.Close()
	var batches []repositories.ReplayBatch
	var inputRefs []*string
	for rows.Next() {
		var b repositories.ReplayBatch
		var inputRef *string
		if err := rows.Scan(&b.ID, &b.SchemaID, &b.SchemaVersion, &b.Options.FromNode, &b.Options.FromFailed,
			&inputRef, &b.State, &b.CreatedAt, &b.EndedAt); err != nil {
			return nil, fmt.Errorf("postgres/replay: scan batch: %w", err)
		}
		batches = append(batches, b)
		inputRefs = append(inputRefs, inputRef)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres/replay: find batches: %w", err)
	}
	for i := range batches {
		b := &batches[i]
		if inputRefs[i] != nil {
			if err := r.journal.getJSON(ctx, *inputRefs[i], &b.Options.Input); err != nil {
				return nil, fmt.Errorf("postgres/replay: get input: %w", err)
			}
		}
		kept, err := r.pool.Query(ctx,
			`SELECT node_id FROM replay_batch_kept_steps WHERE batch_id = $1 ORDER BY node_id`, b.ID)
		if err != nil {
			return nil, fmt.Errorf("postgres/replay: find kept steps: %w", err)
		}
		if b.Options.KeepResults, err = scanStrings(kept); err != nil {
			return nil, err
		}
	}
	return batches, nil
}

// FindBatchItems returns a page of items.
func (r *ReplayRepository) FindBatchItems(batchID string, after, limit int) ([]repositories.ReplayItem, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT i.position, i.source_workflow_id, i.state, COALESCE(i.workflow_id, ''), COALESCE(w.state::text, ''), i.reason
		FROM replay_batch_items i LEFT JOIN workflows w ON w.workflow_id = i.workflow_id
		WHERE i.batch_id = $1 AND i.position > $2
		ORDER BY i.position LIMIT $3
	`, batchID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("postgres/replay: find items: %w", err)
	}
	defer rows.Close()
	var items []repositories.ReplayItem
	for rows.Next() {
		var it repositories.ReplayItem
		if err := rows.Scan(&it.Position, &it.SourceWorkflowID, &it.State, &it.WorkflowID, &it.WorkflowState, &it.Reason); err != nil {
			return nil, fmt.Errorf("postgres/replay: scan item: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// ClaimItems takes items to start. The lock on the batch makes nodes count and claim one at a time.
func (r *ReplayRepository) ClaimItems(batchID string, maxRunning int) ([]repositories.ReplayItem, error) {
	ctx := context.Background()
	timeout := repositories.ReplayClaimTimeout.Microseconds()
	var claimed []repositories.ReplayItem
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var rowID int64
		err := tx.QueryRow(ctx, `
			SELECT id FROM replay_batches WHERE batch_id = $1 AND state = 'running' FOR UPDATE SKIP LOCKED
		`, batchID).Scan(&rowID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("postgres/replay: lock batch: %w", err)
		}
		var active int
		err = tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM replay_batch_items i LEFT JOIN workflows w ON w.workflow_id = i.workflow_id
			WHERE i.batch_id = $1
			  AND ((i.state = 'claimed' AND i.claimed_at > NOW() - $2::bigint * INTERVAL '1 microsecond')
			       OR (i.state = 'started' AND w.state NOT IN ('finished', 'error', 'cancelled')))
		`, batchID, timeout).Scan(&active)
		if err != nil {
			return fmt.Errorf("postgres/replay: count running: %w", err)
		}
		if active >= maxRunning {
			return nil
		}
		rows, err := tx.Query(ctx, `
			SELECT position, source_workflow_id, COALESCE(workflow_id, '') FROM replay_batch_items
			WHERE batch_id = $1
			  AND (state = 'pending' OR (state = 'claimed' AND claimed_at <= NOW() - $2::bigint * INTERVAL '1 microsecond'))
			ORDER BY position LIMIT $3
		`, batchID, timeout, maxRunning-active)
		if err != nil {
			return fmt.Errorf("postgres/replay: find pending: %w", err)
		}
		if claimed, err = scanClaims(rows); err != nil {
			return err
		}
		if len(claimed) == 0 && active == 0 {
			_, err = tx.Exec(ctx,
				`UPDATE replay_batches SET state = 'finished', ended_at = NOW() WHERE id = $1`, rowID)
			if err != nil {
				return fmt.Errorf("postgres/replay: finish batch: %w", err)
			}
		}
		for _, it := range claimed {
			_, err = tx.Exec(ctx, `
				UPDATE replay_batch_items SET state = 'claimed', claimed_at = NOW(), workflow_id = $1
				WHERE batch_id = $2 AND position = $3
			`, it.WorkflowID, batchID, it.Position)
			if err != nil {
				return fmt.Errorf("postgres/replay: claim item: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// scanClaims reads items to claim. An item claimed before keeps the ID of its replay, so a node
// that stopped halfway cannot leave two replays behind.
func scanClaims(rows pgx.Rows) ([]repositories.ReplayItem, error) {
	defer rows.Close()
	var items []repositories.ReplayItem
	for rows.Next() {
		it := repositories.ReplayItem{State: repositories.ReplayItemClaimed}
		if err := rows.Scan(&it.Position, &it.SourceWorkflowID, &it.WorkflowID); err != nil {
			return nil, fmt.Errorf("postgres/replay: scan claim: %w", err)
		}
		if it.WorkflowID == "" {
			it.WorkflowID = uuid.NewString()
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// EndItem records what became of a claimed item.
func (r *ReplayRepository) EndItem(batchID string, position int, state repositories.ReplayItemState, reason string) error {
	_, err := r.pool.Exec(context.Background(), `
		UPDATE replay_batch_items SET state = $1, reason = $2
		WHERE batch_id = $3 AND position = $4 AND state = 'claimed'
	`, string(state), repositories.ReplayReason(reason), batchID, position)
	if err != nil {
		return fmt.Errorf("postgres/replay: end item: %w", err)
	}
	return nil
}

// CancelBatch stops a running batch.
func (r *ReplayRepository) CancelBatch(batchID string) (bool, error) {
	ctx := context.Background()
	var cancelled bool
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE replay_batches SET state = 'cancelled', ended_at = NOW() WHERE batch_id = $1 AND state = 'running'
		`, batchID)
		if err != nil {
			return fmt.Errorf("postgres/replay: cancel batch: %w", err)
		}
		if cancelled = tag.RowsAffected() > 0; !cancelled {
			return nil
		}
		_, err = tx.Exec(ctx,
			`UPDATE replay_batch_items SET state = 'cancelled' WHERE batch_id = $1 AND state = 'pending'`, batchID)
		if err != nil {
			return fmt.Errorf("postgres/replay: cancel items: %w", err)
		}
		return nil
	})
	return cancelled && err == nil, err
}

// DeleteReplayBatches removes batches that ended longer than the retention ago.
func (r *RetentionRepository) DeleteReplayBatches(retention time.Duration) (int, error) {
	ctx := context.Background()
	rows, err := r.pool.Query(ctx, `
		SELECT batch_id FROM replay_batches
		WHERE state IN ('finished', 'cancelled') AND ended_at < NOW() - $1::bigint * INTERVAL '1 microsecond'
	`, retention.Microseconds())
	if err != nil {
		return 0, fmt.Errorf("postgres/retention: find replay batches: %w", err)
	}
	batchIDs, err := scanStrings(rows)
	if err != nil {
		return 0, err
	}
	for i, batchID := range batchIDs {
		if err := r.store.DeletePrefix(ctx, repositories.ReplayBatchPrefix(batchID)); err != nil {
			return i, fmt.Errorf("postgres/retention: delete input of replay batch: %w", err)
		}
		if _, err := r.pool.Exec(ctx, `DELETE FROM replay_batches WHERE batch_id = $1`, batchID); err != nil {
			return i, fmt.Errorf("postgres/retention: delete replay batch: %w", err)
		}
	}
	return len(batchIDs), nil
}
