package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// SlotRepository implements SlotRepository backed by PostgreSQL. Every change of a group starts by
// locking its row, so the replicas take turns. An ended workflow is not counted, even if the
// replica that ran it died before it released the slot.
type SlotRepository struct {
	pool *pgxpool.Pool
}

// NewSlotRepository creates a new PostgreSQL-backed SlotRepository.
func NewSlotRepository(pool *pgxpool.Pool) repositories.SlotRepository {
	return &SlotRepository{pool: pool}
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
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		groupID, err := lockSlotGroup(ctx, tx, req)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx,
			`SELECT acquired_at IS NOT NULL FROM concurrency_slots WHERE workflow_id = $1`, req.WorkflowID).Scan(&acquired)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT `+slotsInUse+` < $1 AND NOT EXISTS (
				SELECT 1 FROM concurrency_slots q WHERE q.group_id = g.id AND q.acquired_at IS NULL)
			FROM concurrency_groups g WHERE g.id = $2
		`, req.Limit, groupID).Scan(&acquired); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO concurrency_slots (group_id, workflow_id, acquired_at, turn_at)
			VALUES ($1, $2, CASE WHEN $3::boolean THEN NOW() END, clock_timestamp() - make_interval(mins => $4))
		`, groupID, req.WorkflowID, acquired, req.Priority)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("postgres/slot: acquire: %w", err)
	}
	return acquired, nil
}

// Take gives the workflow a slot without waiting.
func (r *SlotRepository) Take(req repositories.SlotRequest) error {
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		groupID, err := lockSlotGroup(ctx, tx, req)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO concurrency_slots (group_id, workflow_id, acquired_at)
			VALUES ($1, $2, NOW())
			ON CONFLICT (workflow_id) DO UPDATE
			SET acquired_at = COALESCE(concurrency_slots.acquired_at, NOW())
		`, groupID, req.WorkflowID)
		return err
	})
	if err != nil {
		return fmt.Errorf("postgres/slot: take: %w", err)
	}
	return nil
}

// lockSlotGroup creates the group if needed and locks its row until the transaction ends.
func lockSlotGroup(ctx context.Context, tx pgx.Tx, req repositories.SlotRequest) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO concurrency_groups (schema_id, key_value) VALUES ($1, $2)
		ON CONFLICT (schema_id, key_value) DO UPDATE SET key_value = EXCLUDED.key_value
		RETURNING id
	`, req.SchemaID, req.Key).Scan(&id)
	return id, err
}

// Release frees the slot of a workflow, or takes it out of the queue.
func (r *SlotRepository) Release(workflowID string) error {
	if _, err := r.remove(workflowID, ""); err != nil {
		return fmt.Errorf("postgres/slot: release: %w", err)
	}
	return nil
}

// Leave takes a waiting workflow out of the queue and claims it for nodeID.
func (r *SlotRepository) Leave(nodeID, workflowID string) (bool, error) {
	removed, err := r.remove(workflowID, nodeID)
	if err != nil {
		return false, fmt.Errorf("postgres/slot: leave: %w", err)
	}
	return removed, nil
}

// remove deletes the slot, and the group when it was the last one. With claimFor, it only removes a
// workflow that waits, and claims it for that node.
func (r *SlotRepository) remove(workflowID, claimFor string) (bool, error) {
	ctx := context.Background()
	var removed bool
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var groupID int64
		err := tx.QueryRow(ctx, `
			SELECT g.id FROM concurrency_groups g
			WHERE g.id = (SELECT group_id FROM concurrency_slots WHERE workflow_id = $1)
			FOR UPDATE
		`, workflowID).Scan(&groupID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			DELETE FROM concurrency_slots WHERE workflow_id = $1 AND (acquired_at IS NULL OR NOT $2::boolean)
		`, workflowID, claimFor != "")
		if err != nil {
			return err
		}
		removed = tag.RowsAffected() == 1
		if removed && claimFor != "" {
			if _, err := tx.Exec(ctx, `
				UPDATE workflows SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
				WHERE workflow_id = $2
			`, claimFor, workflowID); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
			DELETE FROM concurrency_groups
			WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM concurrency_slots WHERE group_id = $1)
		`, groupID)
		return err
	})
	return removed && err == nil, err
}

// SchemasWaiting returns the schemas that have workflows in a queue.
func (r *SlotRepository) SchemasWaiting() ([]string, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT DISTINCT g.schema_id FROM concurrency_slots s
		JOIN concurrency_groups g ON g.id = s.group_id
		WHERE s.acquired_at IS NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("postgres/slot: schemas waiting: %w", err)
	}
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("postgres/slot: schemas waiting: %w", err)
	}
	return schemas, nil
}

// Admit gives the free slots of a schema to the workflows whose turn it is.
func (r *SlotRepository) Admit(nodeID, schemaID string, limit int) ([]string, error) {
	ctx := context.Background()
	rows, err := r.pool.Query(ctx, `
		SELECT g.id FROM concurrency_groups g
		JOIN concurrency_slots q ON q.group_id = g.id AND q.acquired_at IS NULL
		WHERE g.schema_id = $1
		GROUP BY g.id
		HAVING $2::bigint = 0 OR `+slotsInUse+` < $2::bigint
		ORDER BY MIN(q.turn_at)
		LIMIT $3
	`, schemaID, limit, repositories.MaxAdmitGroups)
	if err != nil {
		return nil, fmt.Errorf("postgres/slot: find free groups: %w", err)
	}
	groups, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("postgres/slot: find free groups: %w", err)
	}
	var admitted []string
	for _, groupID := range groups {
		ids, err := r.admitGroup(ctx, nodeID, groupID, limit)
		if err != nil {
			// The caller must start what was admitted before the error.
			return admitted, fmt.Errorf("postgres/slot: admit: %w", err)
		}
		admitted = append(admitted, ids...)
	}
	return admitted, nil
}

func (r *SlotRepository) admitGroup(ctx context.Context, nodeID string, groupID int64, limit int) ([]string, error) {
	var ids []string
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var locked int64
		err := tx.QueryRow(ctx,
			`SELECT id FROM concurrency_groups WHERE id = $1 FOR UPDATE SKIP LOCKED`, groupID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another replica is changing it: the next round looks again
		}
		if err != nil {
			return err
		}
		free := repositories.MaxAdmitPerGroup
		if limit > 0 {
			var used int
			if err := tx.QueryRow(ctx,
				`SELECT `+slotsInUse+` FROM concurrency_groups g WHERE g.id = $1`, groupID).Scan(&used); err != nil {
				return err
			}
			free = min(free, limit-used)
		}
		if free <= 0 {
			return nil
		}
		rows, err := tx.Query(ctx, `
			SELECT workflow_id FROM concurrency_slots
			WHERE group_id = $1 AND acquired_at IS NULL
			ORDER BY turn_at, id LIMIT $2
		`, groupID, free)
		if err != nil {
			return err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE concurrency_slots SET acquired_at = NOW() WHERE workflow_id = ANY($1)`, ids); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE workflows SET claimed_by = $1, claimed_at = NOW(), updated_at = NOW()
			WHERE workflow_id = ANY($2)`, nodeID, ids)
		return err
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}
