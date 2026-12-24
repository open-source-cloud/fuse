package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/schedule"
)

// ScheduleRepository is a PostgreSQL-backed ScheduleRepository (ADR-0081).
type ScheduleRepository struct {
	pool *pgxpool.Pool
}

// compile-time assertion.
var _ repositories.ScheduleRepository = (*ScheduleRepository)(nil)

// NewScheduleRepository creates a new PostgreSQL-backed ScheduleRepository.
func NewScheduleRepository(pool *pgxpool.Pool) *ScheduleRepository {
	return &ScheduleRepository{pool: pool}
}

// execer is satisfied by *pgxpool.Pool and pgx.Tx.
type execer interface {
	Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error)
}

// List returns every schedule, ordered by schema.
func (r *ScheduleRepository) List() ([]*schedule.State, error) {
	return r.states(``)
}

// Get returns the schedule of a schema.
func (r *ScheduleRepository) Get(schemaID string) (*schedule.State, error) {
	found, err := r.states(`WHERE schema_id = $1`, schemaID)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, repositories.ErrScheduleNotFound
	}
	return found[0], nil
}

// Create stores a new schedule, unless the schema already has one.
func (r *ScheduleRepository) Create(s *schedule.State) (bool, error) {
	return r.changeOne("create", `
		INSERT INTO schedules (schema_id, expression, timezone, cursor_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (schema_id) DO NOTHING
	`, s.SchemaID, s.Expression, s.Timezone, s.Cursor.UTC())
}

// Redefine sets a new expression, timezone and cursor, and cancels the backfills in progress.
func (r *ScheduleRepository) Redefine(old, s *schedule.State) (bool, error) {
	return r.change("redefine", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		ok, err := changesOne(ctx, tx, `
			UPDATE schedules SET expression = $1, timezone = $2, cursor_at = $3
			WHERE schema_id = $4 AND expression = $5 AND timezone = $6 AND cursor_at = $7
		`, s.Expression, s.Timezone, s.Cursor.UTC(), old.SchemaID, old.Expression, old.Timezone, old.Cursor.UTC())
		if !ok || err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `
			UPDATE schedule_backfills SET status = 'cancelled', ended_at = NOW()
			WHERE schema_id = $1 AND status = 'running'
		`, old.SchemaID)
		return true, err
	})
}

// Delete removes a schedule. Its runs and backfills go by cascade.
func (r *ScheduleRepository) Delete(schemaID string) error {
	if _, err := r.pool.Exec(context.Background(), `DELETE FROM schedules WHERE schema_id = $1`, schemaID); err != nil {
		return fmt.Errorf("postgres/schedule: delete: %w", err)
	}
	return nil
}

// Pause puts a schedule on hold.
func (r *ScheduleRepository) Pause(schemaID, reason string, at time.Time) (bool, error) {
	return r.changeOne("pause", `
		UPDATE schedules SET paused_at = $1, pause_reason = $2 WHERE schema_id = $3 AND paused_at IS NULL
	`, at.UTC(), reason, schemaID)
}

// Resume ends the hold, moves the cursor and stores the backfill of what was missed.
func (r *ScheduleRepository) Resume(schemaID string, cursor time.Time, missed *schedule.Backfill) (bool, error) {
	return r.change("resume", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		ok, err := changesOne(ctx, tx, `
			UPDATE schedules SET paused_at = NULL, pause_reason = '', cursor_at = $1
			WHERE schema_id = $2 AND paused_at IS NOT NULL
		`, cursor.UTC(), schemaID)
		if !ok || err != nil || missed == nil {
			return ok, err
		}
		return true, insertBackfill(ctx, tx, missed)
	})
}

// Advance moves the cursor and stores the runs and the backfill for the slots in between.
func (r *ScheduleRepository) Advance(schemaID string, from, to time.Time, runs []*schedule.Run, missed *schedule.Backfill) (bool, error) {
	return r.change("advance", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		ok, err := changesOne(ctx, tx, `
			UPDATE schedules SET cursor_at = $1 WHERE schema_id = $2 AND cursor_at = $3 AND paused_at IS NULL
		`, to.UTC(), schemaID, from.UTC())
		if !ok || err != nil {
			return false, err
		}
		if missed != nil {
			if err := insertBackfill(ctx, tx, missed); err != nil {
				return false, err
			}
		}
		skipped := false
		for _, run := range runs {
			skipped = skipped || run.Status == schedule.RunSkipped
			if err := insertRun(ctx, tx, run); err != nil {
				return false, err
			}
		}
		if skipped {
			_, err = tx.Exec(ctx, `
				DELETE FROM schedule_runs WHERE schema_id = $1 AND status = 'skipped' AND scheduled_for < $2
			`, schemaID, to.Add(-repositories.SkippedRunRetention).UTC())
		}
		return true, err
	})
}

// ActiveRuns returns the runs that still have something to do, oldest slot first.
func (r *ScheduleRepository) ActiveRuns() ([]*schedule.Run, error) {
	return r.runs(`WHERE r.status IN ('waiting', 'starting', 'started') ORDER BY r.scheduled_for, r.id`)
}

// ListRuns returns a page of the runs of a schema, latest slot first.
func (r *ScheduleRepository) ListRuns(schemaID string, page, size int) ([]*schedule.Run, int, error) {
	var total int
	if err := r.pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM schedule_runs WHERE schema_id = $1`, schemaID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("postgres/schedule: count runs: %w", err)
	}
	runs, err := r.runs(`WHERE r.schema_id = $1 ORDER BY r.scheduled_for DESC, r.id DESC LIMIT $2 OFFSET $3`,
		schemaID, size, (page-1)*size)
	return runs, total, err
}

// SlotsDone returns the slots that need no new run.
func (r *ScheduleRepository) SlotsDone(schemaID string, after, to time.Time) ([]time.Time, error) {
	rows, err := r.pool.Query(context.Background(), `
		SELECT r.scheduled_for FROM schedule_runs r
		LEFT JOIN workflows w ON w.workflow_id = r.workflow_id
		WHERE r.schema_id = $1 AND r.scheduled_for > $2 AND r.scheduled_for <= $3
		  AND r.status <> 'skipped' AND (w.state IS NULL OR w.state NOT IN ('error', 'cancelled'))
	`, schemaID, after.UTC(), to.UTC())
	if err != nil {
		return nil, fmt.Errorf("postgres/schedule: slots done: %w", err)
	}
	defer rows.Close()

	var slots []time.Time
	for rows.Next() {
		var slot time.Time
		if err := rows.Scan(&slot); err != nil {
			return nil, fmt.Errorf("postgres/schedule: scan slot: %w", err)
		}
		slots = append(slots, slot.UTC())
	}
	return slots, rows.Err()
}

// Dispatch marks a run as starting.
func (r *ScheduleRepository) Dispatch(run *schedule.Run, at time.Time) (bool, error) {
	return r.changeOne("dispatch", `
		UPDATE schedule_runs SET status = 'starting', dispatched_at = $1
		WHERE workflow_id = $2 AND status = $3 AND dispatched_at IS NOT DISTINCT FROM $4
	`, at.UTC(), run.WorkflowID, string(run.Status), run.DispatchedAt)
}

// SetRunStatus moves a run from one status to another.
func (r *ScheduleRepository) SetRunStatus(workflowID string, from, to schedule.RunStatus) (bool, error) {
	return r.changeOne("set run status", `
		UPDATE schedule_runs SET status = $1 WHERE workflow_id = $2 AND status = $3
	`, string(to), workflowID, string(from))
}

// CreateBackfill stores a new backfill.
func (r *ScheduleRepository) CreateBackfill(b *schedule.Backfill) error {
	if err := insertBackfill(context.Background(), r.pool, b); err != nil {
		return fmt.Errorf("postgres/schedule: create backfill: %w", err)
	}
	return nil
}

// RunningBackfills returns the backfills in progress, oldest first.
func (r *ScheduleRepository) RunningBackfills() ([]*schedule.Backfill, error) {
	return r.backfills(`WHERE b.status = 'running' ORDER BY b.id`)
}

// ListBackfills returns the backfills of a schema, latest first.
func (r *ScheduleRepository) ListBackfills(schemaID string) ([]*schedule.Backfill, error) {
	return r.backfills(`WHERE b.schema_id = $1 ORDER BY b.id DESC`, schemaID)
}

// GetBackfill returns one backfill of a schema.
func (r *ScheduleRepository) GetBackfill(schemaID, backfillID string) (*schedule.Backfill, error) {
	found, err := r.backfills(`WHERE b.schema_id = $1 AND b.backfill_id = $2`, schemaID, backfillID)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, repositories.ErrBackfillNotFound
	}
	return found[0], nil
}

// AdvanceBackfill moves the cursor of a backfill to the slot of run and stores run.
func (r *ScheduleRepository) AdvanceBackfill(backfillID string, from time.Time, run *schedule.Run) (bool, error) {
	return r.change("advance backfill", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		ok, err := changesOne(ctx, tx, `
			UPDATE schedule_backfills SET cursor_at = $1
			WHERE backfill_id = $2 AND cursor_at = $3 AND status = 'running'
		`, run.ScheduledFor.UTC(), backfillID, from.UTC())
		if !ok || err != nil {
			return false, err
		}
		return true, insertRun(ctx, tx, run)
	})
}

// EndBackfill finishes or cancels a backfill in progress.
func (r *ScheduleRepository) EndBackfill(backfillID string, status schedule.BackfillStatus, at time.Time) (bool, error) {
	return r.changeOne("end backfill", `
		UPDATE schedule_backfills SET status = $1, ended_at = $2 WHERE backfill_id = $3 AND status = 'running'
	`, string(status), at.UTC(), backfillID)
}

// errNotFirst rolls back a change another replica made first.
var errNotFirst = errors.New("changed by another replica")

// change runs fn in a transaction and commits it when fn returns true.
func (r *ScheduleRepository) change(op string, fn func(ctx context.Context, tx pgx.Tx) (bool, error)) (bool, error) {
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		ok, err := fn(ctx, tx)
		if err == nil && !ok {
			return errNotFirst
		}
		return err
	})
	if errors.Is(err, errNotFirst) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("postgres/schedule: %s: %w", op, err)
	}
	return true, nil
}

func (r *ScheduleRepository) changeOne(op, query string, args ...any) (bool, error) {
	ok, err := changesOne(context.Background(), r.pool, query, args...)
	if err != nil {
		return false, fmt.Errorf("postgres/schedule: %s: %w", op, err)
	}
	return ok, nil
}

func changesOne(ctx context.Context, db execer, query string, args ...any) (bool, error) {
	tag, err := db.Exec(ctx, query, args...)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func insertBackfill(ctx context.Context, db execer, b *schedule.Backfill) error {
	_, err := db.Exec(ctx, `
		INSERT INTO schedule_backfills (backfill_id, schema_id, origin, from_at, to_at, cursor_at,
			concurrency, rerun, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, b.ID, b.SchemaID, string(b.Origin), b.From.UTC(), b.To.UTC(), b.Cursor.UTC(),
		b.Concurrency, b.Rerun, string(b.Status), b.CreatedAt.UTC())
	return err
}

// insertRun stores a run. A slot that already has one keeps it.
func insertRun(ctx context.Context, db execer, run *schedule.Run) error {
	_, err := db.Exec(ctx, `
		INSERT INTO schedule_runs (workflow_id, schema_id, scheduled_for, backfill_id, status, dispatched_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (workflow_id) DO NOTHING
	`, run.WorkflowID, run.SchemaID, run.ScheduledFor.UTC(), nullIfEmpty(run.BackfillID), string(run.Status), run.DispatchedAt)
	return err
}

func (r *ScheduleRepository) states(where string, args ...any) ([]*schedule.State, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.pool.Query(context.Background(), `
		SELECT schema_id, expression, timezone, cursor_at, paused_at, pause_reason
		FROM schedules `+where+` ORDER BY schema_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/schedule: list: %w", err)
	}
	defer rows.Close()

	found := make([]*schedule.State, 0)
	for rows.Next() {
		var s schedule.State
		if err := rows.Scan(&s.SchemaID, &s.Expression, &s.Timezone, &s.Cursor, &s.PausedAt, &s.PauseReason); err != nil {
			return nil, fmt.Errorf("postgres/schedule: scan: %w", err)
		}
		s.Cursor, s.PausedAt = s.Cursor.UTC(), utc(s.PausedAt)
		found = append(found, &s)
	}
	return found, rows.Err()
}

func (r *ScheduleRepository) runs(where string, args ...any) ([]*schedule.Run, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.pool.Query(context.Background(), `
		SELECT r.workflow_id, r.schema_id, r.scheduled_for, COALESCE(r.backfill_id, ''), r.status,
			r.dispatched_at, COALESCE(w.state::text, '')
		FROM schedule_runs r
		LEFT JOIN workflows w ON w.workflow_id = r.workflow_id `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/schedule: runs: %w", err)
	}
	defer rows.Close()

	found := make([]*schedule.Run, 0)
	for rows.Next() {
		var run schedule.Run
		if err := rows.Scan(&run.WorkflowID, &run.SchemaID, &run.ScheduledFor, &run.BackfillID, &run.Status,
			&run.DispatchedAt, &run.WorkflowState); err != nil {
			return nil, fmt.Errorf("postgres/schedule: scan run: %w", err)
		}
		run.ScheduledFor, run.DispatchedAt = run.ScheduledFor.UTC(), utc(run.DispatchedAt)
		found = append(found, &run)
	}
	return found, rows.Err()
}

func (r *ScheduleRepository) backfills(where string, args ...any) ([]*schedule.Backfill, error) {
	//nolint:gosec // only fixed SQL is concatenated; values are bound as args
	rows, err := r.pool.Query(context.Background(), `
		SELECT b.backfill_id, b.schema_id, b.origin, b.from_at, b.to_at, b.cursor_at, b.concurrency,
			b.rerun, b.status, b.created_at, b.ended_at,
			(SELECT COUNT(*) FROM schedule_runs r WHERE r.backfill_id = b.backfill_id)
		FROM schedule_backfills b `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("postgres/schedule: backfills: %w", err)
	}
	defer rows.Close()

	found := make([]*schedule.Backfill, 0)
	for rows.Next() {
		var b schedule.Backfill
		if err := rows.Scan(&b.ID, &b.SchemaID, &b.Origin, &b.From, &b.To, &b.Cursor, &b.Concurrency,
			&b.Rerun, &b.Status, &b.CreatedAt, &b.EndedAt, &b.Runs); err != nil {
			return nil, fmt.Errorf("postgres/schedule: scan backfill: %w", err)
		}
		b.From, b.To, b.Cursor = b.From.UTC(), b.To.UTC(), b.Cursor.UTC()
		b.CreatedAt, b.EndedAt = b.CreatedAt.UTC(), utc(b.EndedAt)
		found = append(found, &b)
	}
	return found, rows.Err()
}
