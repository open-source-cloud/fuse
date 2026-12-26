package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"

	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// AwakeableRepository implements AwakeableRepository backed by PostgreSQL + ObjectStore.
type AwakeableRepository struct {
	pool  *pgxpool.Pool
	store objectstore.ObjectStore
}

// NewAwakeableRepository creates a new PostgreSQL-backed AwakeableRepository.
func NewAwakeableRepository(pool *pgxpool.Pool, store objectstore.ObjectStore) repositories.AwakeableRepository {
	return &AwakeableRepository{pool: pool, store: store}
}

func awakeableResultKey(id string) string {
	return fmt.Sprintf("awakeables/%s/result.json", id)
}

const awakeableColumns = `a.awakeable_id, a.workflow_id, a.exec_id, a.thread_id, a.status,
	a.timeout_ns, a.deadline_at, a.result_ref, a.created_at, COALESCE(a.wait_key, ''), COALESCE(a.filter, '')`

// Save stores an awakeable.
func (r *AwakeableRepository) Save(awakeable *workflow.Awakeable) error {
	ctx := context.Background()

	var resultRef *string
	if awakeable.Result != nil {
		key := awakeableResultKey(awakeable.ID)
		data, err := json.Marshal(awakeable.Result)
		if err != nil {
			return fmt.Errorf("postgres/awakeable: marshal result: %w", err)
		}
		if err := r.store.Put(ctx, key, data); err != nil {
			return fmt.Errorf("postgres/awakeable: put result: %w", err)
		}
		resultRef = &key
	}

	var timeoutNs *int64
	if awakeable.Timeout > 0 {
		ns := int64(awakeable.Timeout / time.Nanosecond)
		timeoutNs = &ns
	}

	var deadlineAt *time.Time
	if !awakeable.DeadlineAt.IsZero() {
		deadlineAt = &awakeable.DeadlineAt
	}

	_, err := r.pool.Exec(ctx, `
		INSERT INTO awakeables (
			awakeable_id, workflow_id, exec_id, thread_id,
			status, timeout_ns, deadline_at, result_ref, created_at, wait_key, filter, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), NULLIF($11, ''), NOW())
		ON CONFLICT (awakeable_id) DO UPDATE SET
			status = EXCLUDED.status,
			timeout_ns = EXCLUDED.timeout_ns,
			deadline_at = EXCLUDED.deadline_at,
			result_ref = EXCLUDED.result_ref,
			updated_at = NOW()
	`,
		awakeable.ID, awakeable.WorkflowID.String(), awakeable.ExecID.String(),
		safeUint16ToInt16(awakeable.ThreadID), string(awakeable.Status),
		timeoutNs, deadlineAt, resultRef, awakeable.CreatedAt, awakeable.Key, awakeable.Filter,
	)
	if err != nil {
		return fmt.Errorf("postgres/awakeable: save: %w", err)
	}
	return nil
}

// FindByID retrieves an awakeable by its ID.
func (r *AwakeableRepository) FindByID(id string) (*workflow.Awakeable, error) {
	ctx := context.Background()

	a, resultRef, err := scanAwakeable(r.pool.QueryRow(ctx,
		`SELECT `+awakeableColumns+` FROM awakeables a WHERE a.awakeable_id = $1`, id))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, repositories.ErrAwakeableNotFound
		}
		return nil, fmt.Errorf("postgres/awakeable: find by id: %w", err)
	}

	if resultRef != nil {
		if err := r.fetchResult(ctx, *resultRef, a); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// FindPending retrieves all pending awakeables for a given workflow.
func (r *AwakeableRepository) FindPending(workflowID string) ([]*workflow.Awakeable, error) {
	return r.query("find pending", "",
		`SELECT `+awakeableColumns+` FROM awakeables a WHERE a.workflow_id = $1 AND a.status = 'pending' ORDER BY a.id`,
		workflowID)
}

// FindWaiting returns the awakeables with a key that can still be resolved, newest first.
func (r *AwakeableRepository) FindWaiting(environment, key string) ([]*workflow.Awakeable, error) {
	return r.query("find waiting", environment, `
		SELECT `+awakeableColumns+` FROM awakeables a JOIN workflows w ON w.workflow_id = a.workflow_id
		WHERE a.wait_key = $1 AND a.status = 'pending' AND w.environment = $2
			AND w.state NOT IN ('finished', 'error', 'cancelled')
			AND (a.deadline_at IS NULL OR a.deadline_at > $3)
		ORDER BY a.id DESC`, key, environment, time.Now())
}

// FindResolvedBy returns the awakeables with a key that resolvedBy resolved, newest first.
func (r *AwakeableRepository) FindResolvedBy(environment, key, resolvedBy string) ([]*workflow.Awakeable, error) {
	return r.query("find resolved", environment, `
		SELECT `+awakeableColumns+` FROM awakeables a JOIN workflows w ON w.workflow_id = a.workflow_id
		WHERE a.wait_key = $1 AND a.status = 'resolved' AND a.resolved_by = $2 AND w.environment = $3
		ORDER BY a.id DESC`, key, resolvedBy, environment)
}

// query lists awakeables. Only a search by environment knows their environment.
func (r *AwakeableRepository) query(what, environment, query string, args ...any) ([]*workflow.Awakeable, error) {
	rows, err := r.pool.Query(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/awakeable: %s: %w", what, err)
	}
	defer rows.Close()

	var result []*workflow.Awakeable
	for rows.Next() {
		a, _, err := scanAwakeable(rows)
		if err != nil {
			return nil, fmt.Errorf("postgres/awakeable: scan row: %w", err)
		}
		a.Environment = environment
		result = append(result, a)
	}
	return result, rows.Err()
}

// Resolve resolves an awakeable with the given result data.
func (r *AwakeableRepository) Resolve(id string, result map[string]any, resolvedBy string) error {
	ctx := context.Background()

	// A file of its own: of two answers that arrive together, the one that loses must not replace the
	// result of the other.
	key := fmt.Sprintf("awakeables/%s/result-%s.json", id, uuid.NewString())
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("postgres/awakeable: marshal result: %w", err)
	}
	if err := r.store.Put(ctx, key, data); err != nil {
		return fmt.Errorf("postgres/awakeable: put result: %w", err)
	}

	// Atomically update only if still pending
	tag, err := r.pool.Exec(ctx, `
		UPDATE awakeables SET status = 'resolved', result_ref = $1, resolved_by = NULLIF($2, ''), updated_at = NOW()
		WHERE awakeable_id = $3 AND status = 'pending'
	`, key, resolvedBy, id)
	if err != nil {
		return fmt.Errorf("postgres/awakeable: resolve: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return repositories.ErrAwakeableNotFound
	}
	return nil
}

// Close ends a pending awakeable without a result.
func (r *AwakeableRepository) Close(id string, status workflow.AwakeableStatus) error {
	tag, err := r.pool.Exec(context.Background(), `
		UPDATE awakeables SET status = $1, updated_at = NOW()
		WHERE awakeable_id = $2 AND status = 'pending'
	`, string(status), id)
	if err != nil {
		return fmt.Errorf("postgres/awakeable: close: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return repositories.ErrAwakeableNotFound
	}
	return nil
}

func scanAwakeable(row pgx.Row) (*workflow.Awakeable, *string, error) {
	var (
		a          workflow.Awakeable
		wfID       string
		execID     string
		threadID   int16
		status     string
		timeoutNs  *int64
		deadlineAt *time.Time
		resultRef  *string
	)
	if err := row.Scan(
		&a.ID, &wfID, &execID, &threadID, &status,
		&timeoutNs, &deadlineAt, &resultRef, &a.CreatedAt, &a.Key, &a.Filter,
	); err != nil {
		return nil, nil, err
	}

	a.WorkflowID = pkgwf.ID(wfID)
	a.ExecID = pkgwf.ExecID(execID)
	a.ThreadID = safeInt16ToUint16(threadID)
	a.Status = workflow.AwakeableStatus(status)
	if timeoutNs != nil {
		a.Timeout = time.Duration(*timeoutNs)
	}
	if deadlineAt != nil {
		a.DeadlineAt = *deadlineAt
	}
	return &a, resultRef, nil
}

func (r *AwakeableRepository) fetchResult(ctx context.Context, ref string, a *workflow.Awakeable) error {
	data, err := r.store.Get(ctx, ref)
	if err != nil {
		return fmt.Errorf("postgres/awakeable: get result %q: %w", ref, err)
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("postgres/awakeable: unmarshal result: %w", err)
	}
	a.Result = result
	return nil
}
