package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// AwakeableRepository implements AwakeableRepository backed by MySQL + ObjectStore.
type AwakeableRepository struct {
	db    *sql.DB
	store objectstore.ObjectStore
}

// NewAwakeableRepository creates a new MySQL-backed AwakeableRepository.
func NewAwakeableRepository(db *sql.DB, store objectstore.ObjectStore) repositories.AwakeableRepository {
	return &AwakeableRepository{db: db, store: store}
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
		key, err := putJSON(ctx, r.store, awakeableResultKey(awakeable.ID), awakeable.Result)
		if err != nil {
			return fmt.Errorf("mysql/awakeable: put result: %w", err)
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
		d := awakeable.DeadlineAt.UTC()
		deadlineAt = &d
	}

	_, err := r.db.ExecContext(ctx, `
		INSERT INTO awakeables (
			awakeable_id, workflow_id, exec_id, thread_id,
			status, timeout_ns, deadline_at, result_ref, created_at, wait_key, filter, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NOW(6)) AS new
		ON DUPLICATE KEY UPDATE
			status = new.status,
			timeout_ns = new.timeout_ns,
			deadline_at = new.deadline_at,
			result_ref = new.result_ref,
			updated_at = NOW(6)
	`,
		awakeable.ID, awakeable.WorkflowID.String(), awakeable.ExecID.String(),
		awakeable.ThreadID, string(awakeable.Status),
		timeoutNs, deadlineAt, resultRef, awakeable.CreatedAt.UTC(), awakeable.Key, awakeable.Filter,
	)
	if err != nil {
		return fmt.Errorf("mysql/awakeable: save: %w", err)
	}
	return nil
}

// FindByID retrieves an awakeable by its ID.
func (r *AwakeableRepository) FindByID(id string) (*workflow.Awakeable, error) {
	ctx := context.Background()

	a, resultRef, err := scanAwakeable(r.db.QueryRowContext(ctx,
		`SELECT `+awakeableColumns+` FROM awakeables a WHERE a.awakeable_id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, repositories.ErrAwakeableNotFound
		}
		return nil, fmt.Errorf("mysql/awakeable: find by id: %w", err)
	}

	if resultRef != nil {
		var result map[string]any
		if err := getJSON(ctx, r.store, *resultRef, &result); err != nil {
			return nil, fmt.Errorf("mysql/awakeable: get result: %w", err)
		}
		a.Result = result
	}
	return a, nil
}

// FindPending retrieves all pending awakeables for a given workflow.
func (r *AwakeableRepository) FindPending(workflowID string) ([]*workflow.Awakeable, error) {
	return r.query("find pending", "",
		`SELECT `+awakeableColumns+` FROM awakeables a WHERE a.workflow_id = ? AND a.status = 'pending' ORDER BY a.id`,
		workflowID)
}

// FindWaiting returns the awakeables with a key that can still be resolved, newest first.
func (r *AwakeableRepository) FindWaiting(environment, key string) ([]*workflow.Awakeable, error) {
	return r.query("find waiting", environment, `
		SELECT `+awakeableColumns+` FROM awakeables a JOIN workflows w ON w.workflow_id = a.workflow_id
		WHERE a.wait_key = ? AND a.status = 'pending' AND w.environment = ?
			AND w.state NOT IN ('finished', 'error', 'cancelled')
			AND (a.deadline_at IS NULL OR a.deadline_at > ?)
		ORDER BY a.id DESC`, key, environment, time.Now().UTC())
}

// FindResolvedBy returns the awakeables with a key that resolvedBy resolved, newest first.
func (r *AwakeableRepository) FindResolvedBy(environment, key, resolvedBy string) ([]*workflow.Awakeable, error) {
	return r.query("find resolved", environment, `
		SELECT `+awakeableColumns+` FROM awakeables a JOIN workflows w ON w.workflow_id = a.workflow_id
		WHERE a.wait_key = ? AND a.status = 'resolved' AND a.resolved_by = ? AND w.environment = ?
		ORDER BY a.id DESC`, key, resolvedBy, environment)
}

// query lists awakeables. Only a search by environment knows their environment.
func (r *AwakeableRepository) query(what, environment, query string, args ...any) ([]*workflow.Awakeable, error) {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql/awakeable: %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()

	var result []*workflow.Awakeable
	for rows.Next() {
		a, _, err := scanAwakeable(rows)
		if err != nil {
			return nil, fmt.Errorf("mysql/awakeable: scan row: %w", err)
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
	key, err := putJSON(ctx, r.store, fmt.Sprintf("awakeables/%s/result-%s.json", id, uuid.NewString()), result)
	if err != nil {
		return fmt.Errorf("mysql/awakeable: put result: %w", err)
	}

	// Only a pending awakeable can be resolved.
	res, err := r.db.ExecContext(ctx, `
		UPDATE awakeables SET status = 'resolved', result_ref = ?, resolved_by = NULLIF(?, ''), updated_at = NOW(6)
		WHERE awakeable_id = ? AND status = 'pending'
	`, key, resolvedBy, id)
	if err != nil {
		return fmt.Errorf("mysql/awakeable: resolve: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return repositories.ErrAwakeableNotFound
	}
	return nil
}

// Close ends a pending awakeable without a result.
func (r *AwakeableRepository) Close(id string, status workflow.AwakeableStatus) error {
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE awakeables SET status = ?, updated_at = NOW(6)
		WHERE awakeable_id = ? AND status = 'pending'
	`, string(status), id)
	if err != nil {
		return fmt.Errorf("mysql/awakeable: close: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("mysql/awakeable: close: %w", err)
	}
	if n == 0 {
		return repositories.ErrAwakeableNotFound
	}
	return nil
}

func scanAwakeable(row rowScanner) (*workflow.Awakeable, *string, error) {
	var (
		a          workflow.Awakeable
		wfID       string
		execID     string
		status     string
		timeoutNs  *int64
		deadlineAt *time.Time
		resultRef  *string
	)
	if err := row.Scan(
		&a.ID, &wfID, &execID, &a.ThreadID, &status,
		&timeoutNs, &deadlineAt, &resultRef, &a.CreatedAt, &a.Key, &a.Filter,
	); err != nil {
		return nil, nil, err
	}

	a.WorkflowID = pkgwf.ID(wfID)
	a.ExecID = pkgwf.ExecID(execID)
	a.Status = workflow.AwakeableStatus(status)
	if timeoutNs != nil {
		a.Timeout = time.Duration(*timeoutNs)
	}
	if deadlineAt != nil {
		a.DeadlineAt = *deadlineAt
	}
	return &a, resultRef, nil
}
