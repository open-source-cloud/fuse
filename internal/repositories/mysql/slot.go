package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// SlotRepository implements SlotRepository backed by MySQL. Every change of a group starts by
// locking its row, so the replicas take turns. An ended workflow is not counted, even if the
// replica that ran it died before it released the slot.
type SlotRepository struct {
	db *sql.DB
}

// NewSlotRepository creates a new MySQL-backed SlotRepository.
func NewSlotRepository(db *sql.DB) repositories.SlotRepository {
	return &SlotRepository{db: db}
}

// slotsInUse counts the slots of the group "g".
const slotsInUse = `(
	SELECT COUNT(*) FROM concurrency_slots s
	JOIN workflows w ON w.workflow_id = s.workflow_id
	WHERE s.group_id = g.id AND s.acquired_at IS NOT NULL
	  AND w.state NOT IN ('finished', 'error', 'cancelled'))`

// Acquire gives the workflow a slot or puts it in the queue.
func (r *SlotRepository) Acquire(req repositories.SlotRequest) (bool, error) {
	ctx := context.Background()
	var acquired bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		groupID, err := lockSlotGroup(ctx, tx, req)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx,
			`SELECT acquired_at IS NOT NULL FROM concurrency_slots WHERE workflow_id = ?`, req.WorkflowID).Scan(&acquired)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT `+slotsInUse+` < ? AND NOT EXISTS (
				SELECT 1 FROM concurrency_slots q WHERE q.group_id = g.id AND q.acquired_at IS NULL)
			FROM concurrency_groups g WHERE g.id = ?
		`, req.Limit, groupID).Scan(&acquired); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO concurrency_slots (group_id, workflow_id, acquired_at, turn_at)
			VALUES (?, ?, IF(?, NOW(6), NULL), NOW(6) - INTERVAL ? MINUTE)
		`, groupID, req.WorkflowID, acquired, req.Priority)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("mysql/slot: acquire: %w", err)
	}
	return acquired, nil
}

// Take gives the workflow a slot without waiting.
func (r *SlotRepository) Take(req repositories.SlotRequest) error {
	ctx := context.Background()
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		groupID, err := lockSlotGroup(ctx, tx, req)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO concurrency_slots (group_id, workflow_id, acquired_at)
			VALUES (?, ?, NOW(6))
			ON DUPLICATE KEY UPDATE acquired_at = COALESCE(acquired_at, NOW(6))
		`, groupID, req.WorkflowID)
		return err
	})
	if err != nil {
		return fmt.Errorf("mysql/slot: take: %w", err)
	}
	return nil
}

// lockSlotGroup creates the group if needed and locks its row until the transaction ends.
func lockSlotGroup(ctx context.Context, tx *sql.Tx, req repositories.SlotRequest) (int64, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO concurrency_groups (schema_id, key_value) VALUES (?, ?)
		ON DUPLICATE KEY UPDATE id = LAST_INSERT_ID(id)
	`, req.SchemaID, req.Key)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Release frees the slot of a workflow, or takes it out of the queue.
func (r *SlotRepository) Release(workflowID string) error {
	if _, err := r.remove(workflowID, ""); err != nil {
		return fmt.Errorf("mysql/slot: release: %w", err)
	}
	return nil
}

// Leave takes a waiting workflow out of the queue and claims it for nodeID.
func (r *SlotRepository) Leave(nodeID, workflowID string) (bool, error) {
	removed, err := r.remove(workflowID, nodeID)
	if err != nil {
		return false, fmt.Errorf("mysql/slot: leave: %w", err)
	}
	return removed, nil
}

// remove deletes the slot, and the group when it was the last one. With claimFor, it only removes a
// workflow that waits, and claims it for that node.
func (r *SlotRepository) remove(workflowID, claimFor string) (bool, error) {
	ctx := context.Background()
	var removed bool
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		removed = false
		var groupID int64
		err := tx.QueryRowContext(ctx, `
			SELECT g.id FROM concurrency_groups g
			WHERE g.id = (SELECT group_id FROM concurrency_slots WHERE workflow_id = ?)
			FOR UPDATE
		`, workflowID).Scan(&groupID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM concurrency_slots WHERE workflow_id = ? AND (acquired_at IS NULL OR NOT ?)
		`, workflowID, claimFor != "")
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		removed = n == 1
		if removed && claimFor != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE workflows SET claimed_by = ?, claimed_at = NOW(6), updated_at = NOW(6)
				WHERE workflow_id = ?
			`, claimFor, workflowID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `
			DELETE FROM concurrency_groups
			WHERE id = ? AND NOT EXISTS (SELECT 1 FROM concurrency_slots WHERE group_id = ?)
		`, groupID, groupID)
		return err
	})
	return removed, err
}

// SchemasWaiting returns the schemas that have workflows in a queue.
func (r *SlotRepository) SchemasWaiting() ([]string, error) {
	schemas, err := queryColumn[string](context.Background(), r.db, `
		SELECT DISTINCT g.schema_id FROM concurrency_slots s
		JOIN concurrency_groups g ON g.id = s.group_id
		WHERE s.acquired_at IS NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("mysql/slot: schemas waiting: %w", err)
	}
	return schemas, nil
}

// Admit gives the free slots of a schema to the workflows whose turn it is.
func (r *SlotRepository) Admit(nodeID, schemaID string, limit int) ([]string, error) {
	ctx := context.Background()
	groups, err := queryColumn[int64](ctx, r.db, `
		SELECT g.id FROM concurrency_groups g
		JOIN concurrency_slots q ON q.group_id = g.id AND q.acquired_at IS NULL
		WHERE g.schema_id = ?
		GROUP BY g.id
		HAVING ? = 0 OR `+slotsInUse+` < ?
		ORDER BY MIN(q.turn_at)
		LIMIT ?
	`, schemaID, limit, limit, repositories.MaxAdmitGroups)
	if err != nil {
		return nil, fmt.Errorf("mysql/slot: find free groups: %w", err)
	}
	var admitted []string
	for _, groupID := range groups {
		ids, err := r.admitGroup(ctx, nodeID, groupID, limit)
		if err != nil {
			// The caller must start what was admitted before the error.
			return admitted, fmt.Errorf("mysql/slot: admit: %w", err)
		}
		admitted = append(admitted, ids...)
	}
	return admitted, nil
}

func (r *SlotRepository) admitGroup(ctx context.Context, nodeID string, groupID int64, limit int) ([]string, error) {
	var ids []string
	err := withTx(ctx, r.db, func(tx *sql.Tx) error {
		ids = nil
		var locked int64
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM concurrency_groups WHERE id = ? FOR UPDATE SKIP LOCKED`, groupID).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // another replica is changing it: the next round looks again
		}
		if err != nil {
			return err
		}
		free := repositories.MaxAdmitPerGroup
		if limit > 0 {
			var used int
			if err := tx.QueryRowContext(ctx,
				`SELECT `+slotsInUse+` FROM concurrency_groups g WHERE g.id = ?`, groupID).Scan(&used); err != nil {
				return err
			}
			free = min(free, limit-used)
		}
		if free <= 0 {
			return nil
		}
		ids, err = queryColumn[string](ctx, tx, `
			SELECT workflow_id FROM concurrency_slots
			WHERE group_id = ? AND acquired_at IS NULL
			ORDER BY turn_at, id LIMIT ?
		`, groupID, free)
		if err != nil || len(ids) == 0 {
			return err
		}
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		in := inPlaceholders(len(ids))
		//nolint:gosec // only "?" placeholders are concatenated; values are bound as args
		if _, err := tx.ExecContext(ctx,
			`UPDATE concurrency_slots SET acquired_at = NOW(6) WHERE workflow_id IN (`+in+`)`, args...); err != nil {
			return err
		}
		//nolint:gosec // only "?" placeholders are concatenated; values are bound as args
		_, err = tx.ExecContext(ctx, `
			UPDATE workflows SET claimed_by = ?, claimed_at = NOW(6), updated_at = NOW(6)
			WHERE workflow_id IN (`+in+`)`, append([]any{nodeID}, args...)...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// queryColumn returns the values of a query with one column.
func queryColumn[T any](ctx context.Context, db interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var values []T
	for rows.Next() {
		var value T
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}
