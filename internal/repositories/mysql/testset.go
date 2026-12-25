package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/testset"
)

// insertRows is how many rows one INSERT adds. MySQL accepts 65535 values in a statement.
const insertRows = 1000

// TestSetRepository is a MySQL-backed TestSetRepository (ADR-0083).
type TestSetRepository struct {
	db *sql.DB
}

// compile-time assertion.
var _ repositories.TestSetRepository = (*TestSetRepository)(nil)

// NewTestSetRepository creates a new MySQL-backed TestSetRepository.
func NewTestSetRepository(db *sql.DB) *TestSetRepository {
	return &TestSetRepository{db: db}
}

// SaveSet creates or replaces a test set and its checks.
func (r *TestSetRepository) SaveSet(s *testset.TestSet) error {
	return r.tx("save set", func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO test_sets (test_set_id, name, schema_id, step_id, mocks_hash, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) AS new
			ON DUPLICATE KEY UPDATE name = new.name, schema_id = new.schema_id, step_id = new.step_id,
				mocks_hash = new.mocks_hash, updated_at = new.updated_at
		`, s.ID, s.Name, s.SchemaID, s.Step, s.MocksHash, s.UpdatedAt, s.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM test_set_checks WHERE test_set_id = ?`, s.ID); err != nil {
			return err
		}
		rows := make([][]any, 0, len(s.Checks))
		for i, c := range s.Checks {
			rows = append(rows, []any{s.ID, i, c.Name, c.Field, string(c.Kind), c.Tolerance})
		}
		return insert(ctx, tx, `INSERT INTO test_set_checks (test_set_id, position, name, field, kind, tolerance)`, rows, "")
	})
}

// FindSet returns a test set.
func (r *TestSetRepository) FindSet(id string) (*testset.TestSet, error) {
	list, err := r.findSets(`WHERE s.test_set_id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, testset.ErrNotFound
	}
	return list[0], nil
}

// ListSets returns every test set by id.
func (r *TestSetRepository) ListSets() ([]*testset.TestSet, error) { return r.findSets("") }

func (r *TestSetRepository) findSets(where string, args ...any) ([]*testset.TestSet, error) {
	list := make([]*testset.TestSet, 0)
	err := r.query("find sets", `
		SELECT s.test_set_id, s.name, s.schema_id, s.step_id, s.mocks_hash, s.created_at, s.updated_at,
			c.name, c.field, c.kind, c.tolerance
		FROM test_sets s
		JOIN test_set_checks c ON c.test_set_id = s.test_set_id
		`+where+`
		ORDER BY s.test_set_id, c.position`, args, func(rows *sql.Rows) error {
		var (
			s testset.TestSet
			c testset.Check
		)
		if err := rows.Scan(&s.ID, &s.Name, &s.SchemaID, &s.Step, &s.MocksHash, &s.CreatedAt, &s.UpdatedAt,
			&c.Name, &c.Field, &c.Kind, &c.Tolerance); err != nil {
			return err
		}
		if len(list) == 0 || list[len(list)-1].ID != s.ID {
			list = append(list, &s)
		}
		last := list[len(list)-1]
		last.Checks = append(last.Checks, c)
		return nil
	})
	return list, err
}

// DeleteSet deletes a test set with its examples and runs.
func (r *TestSetRepository) DeleteSet(id string) error {
	return r.deleteOne("delete set", `DELETE FROM test_sets WHERE test_set_id = ?`, id)
}

// SaveExamples adds examples or replaces the ones with the same id.
func (r *TestSetRepository) SaveExamples(setID string, examples []testset.ExampleRef) error {
	return r.tx("save examples", func(ctx context.Context, tx *sql.Tx) error {
		if err := lockSet(ctx, tx, setID); err != nil {
			return err
		}
		rows := make([][]any, 0, len(examples))
		for _, e := range examples {
			rows = append(rows, []any{setID, e.ID, e.Hash})
		}
		return insert(ctx, tx, `INSERT INTO test_set_examples (test_set_id, example_id, content_hash)`, rows,
			` AS new ON DUPLICATE KEY UPDATE content_hash = new.content_hash`)
	})
}

// lockSet keeps the test set from being deleted until the transaction ends.
func lockSet(ctx context.Context, tx *sql.Tx, setID string) error {
	var found int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM test_sets WHERE test_set_id = ? FOR UPDATE`, setID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return testset.ErrNotFound
	}
	return err
}

// ListExamples returns the examples in the order they were added.
func (r *TestSetRepository) ListExamples(setID string) ([]testset.ExampleRef, error) {
	list := make([]testset.ExampleRef, 0)
	err := r.query("list examples", `
		SELECT example_id, content_hash FROM test_set_examples WHERE test_set_id = ? ORDER BY id
	`, []any{setID}, func(rows *sql.Rows) error {
		var e testset.ExampleRef
		if err := rows.Scan(&e.ID, &e.Hash); err != nil {
			return err
		}
		list = append(list, e)
		return nil
	})
	return list, err
}

// DeleteExample deletes an example.
func (r *TestSetRepository) DeleteExample(setID, exampleID string) error {
	return r.deleteOne("delete example", `DELETE FROM test_set_examples WHERE test_set_id = ? AND example_id = ?`, setID, exampleID)
}

// CreateRun stores a run, with a pending result for each example.
func (r *TestSetRepository) CreateRun(run *testset.Run, examples []testset.ExampleRef) error {
	return r.tx("create run", func(ctx context.Context, tx *sql.Tx) error {
		if err := lockSet(ctx, tx, run.TestSetID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO test_runs (run_id, test_set_id, name, status, schema_version, plan_hash, error, created_at)
			VALUES (?, ?, ?, ?, ?, ?, '', ?)
		`, run.ID, run.TestSetID, run.Name, string(run.Status), run.SchemaVersion, run.PlanHash, run.CreatedAt); err != nil {
			return err
		}
		rows := make([][]any, 0, len(examples))
		for i, e := range examples {
			rows = append(rows, []any{run.ID, i, e.ID, e.Hash})
		}
		return insert(ctx, tx, `INSERT INTO test_run_results (run_id, position, example_id, content_hash)`, rows, "")
	})
}

// FindRun returns a run.
func (r *TestSetRepository) FindRun(id string) (*testset.Run, error) {
	list, err := r.findRuns(`WHERE run_id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, testset.ErrNotFound
	}
	return list[0], nil
}

// ListRuns returns the runs of a test set, newest first.
func (r *TestSetRepository) ListRuns(setID string) ([]*testset.Run, error) {
	return r.findRuns(`WHERE test_set_id = ? ORDER BY id DESC`, setID)
}

func (r *TestSetRepository) findRuns(where string, args ...any) ([]*testset.Run, error) {
	list := make([]*testset.Run, 0)
	err := r.query("find runs", `
		SELECT run_id, test_set_id, name, status, schema_version, plan_hash, error, created_at, finished_at
		FROM test_runs `+where, args, func(rows *sql.Rows) error {
		var run testset.Run
		if err := rows.Scan(&run.ID, &run.TestSetID, &run.Name, &run.Status, &run.SchemaVersion, &run.PlanHash,
			&run.Error, &run.CreatedAt, &run.FinishedAt); err != nil {
			return err
		}
		list = append(list, &run)
		return nil
	})
	return list, err
}

// ClaimRun makes owner the one that executes the run.
func (r *TestSetRepository) ClaimRun(runID, owner string, now, staleBefore time.Time) (bool, error) {
	n, err := r.exec("claim run", `
		UPDATE test_runs SET owner = ?, heartbeat_at = ?
		WHERE run_id = ? AND status = 'running' AND (owner IS NULL OR heartbeat_at < ?)
	`, owner, now, runID, staleBefore)
	return n == 1, err
}

// Heartbeat records the owner's sign of life.
func (r *TestSetRepository) Heartbeat(runID, owner string, now time.Time) (bool, error) {
	n, err := r.exec("heartbeat", `
		UPDATE test_runs SET heartbeat_at = ? WHERE run_id = ? AND owner = ? AND status = 'running'
	`, now, runID, owner)
	return n == 1, err
}

// ReleaseRun lets another owner claim the run at once.
func (r *TestSetRepository) ReleaseRun(runID, owner string) error {
	_, err := r.exec("release run", `UPDATE test_runs SET owner = NULL WHERE run_id = ? AND owner = ?`, runID, owner)
	return err
}

// UnownedRuns returns the running runs without a sign of life after staleBefore.
func (r *TestSetRepository) UnownedRuns(staleBefore time.Time) ([]string, error) {
	ids := make([]string, 0)
	err := r.query("unowned runs", `
		SELECT run_id FROM test_runs WHERE status = 'running' AND (owner IS NULL OR heartbeat_at < ?)
	`, []any{staleBefore}, func(rows *sql.Rows) error {
		var id string
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	})
	return ids, err
}

// FinishRun ends a run of the owner.
func (r *TestSetRepository) FinishRun(runID, owner string, status testset.RunStatus, message string, at time.Time) (bool, error) {
	n, err := r.exec("finish run", `
		UPDATE test_runs SET status = ?, error = ?, finished_at = ? WHERE run_id = ? AND owner = ? AND status = 'running'
	`, string(status), message, at, runID, owner)
	return n == 1, err
}

// CancelRun ends a run whoever owns it.
func (r *TestSetRepository) CancelRun(runID string, at time.Time) (bool, error) {
	n, err := r.exec("cancel run", `
		UPDATE test_runs SET status = 'cancelled', finished_at = ? WHERE run_id = ? AND status = 'running'
	`, at, runID)
	return n == 1, err
}

// SaveResult stores the outcome of a pending example.
func (r *TestSetRepository) SaveResult(runID string, result *testset.Result) (bool, error) {
	saved := false
	err := r.tx("save result", func(ctx context.Context, tx *sql.Tx) error {
		saved = false // the transaction may run again after a deadlock
		res, err := tx.ExecContext(ctx, `
			UPDATE test_run_results SET status = ?, error = ?, prompt_tokens = ?, completion_tokens = ?,
				cost_nano_usd = ?, duration_ms = ?, detail_hash = ?
			WHERE run_id = ? AND position = ? AND status = 'pending'
		`, string(result.Status), result.Error, result.PromptTokens, result.CompletionTokens,
			result.CostNanoUSD, result.Duration.Milliseconds(), result.DetailHash, runID, result.Position)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		var scores, labels [][]any
		for _, s := range result.Scores {
			scores = append(scores, []any{runID, result.Position, s.Check, s.Passed})
			for _, label := range s.Expected {
				labels = append(labels, []any{runID, result.Position, s.Check, repositories.LabelExpected, label})
			}
			for _, label := range s.Actual {
				labels = append(labels, []any{runID, result.Position, s.Check, repositories.LabelActual, label})
			}
		}
		if err := insert(ctx, tx, `INSERT INTO test_run_scores (run_id, position, check_name, passed)`, scores, ""); err != nil {
			return err
		}
		if err := insert(ctx, tx, `INSERT INTO test_run_score_labels (run_id, position, check_name, side, label)`, labels, ""); err != nil {
			return err
		}
		saved = true
		return nil
	})
	return saved && err == nil, err
}

// ListResults returns every result of a run in order.
func (r *TestSetRepository) ListResults(runID string) ([]*testset.Result, error) {
	list := make([]*testset.Result, 0)
	err := r.query("list results", `
		SELECT r.position, r.example_id, r.content_hash, r.status, COALESCE(r.error, ''), r.prompt_tokens,
			r.completion_tokens, r.cost_nano_usd, r.duration_ms, COALESCE(r.detail_hash, ''),
			s.check_name, s.passed, l.side, l.label
		FROM test_run_results r
		LEFT JOIN test_run_scores s ON s.run_id = r.run_id AND s.position = r.position
		LEFT JOIN test_run_score_labels l
			ON l.run_id = s.run_id AND l.position = s.position AND l.check_name = s.check_name
		WHERE r.run_id = ?
		ORDER BY r.position, s.check_name, l.label
	`, []any{runID}, func(rows *sql.Rows) error {
		var (
			row        repositories.TestResultRow
			durationMs int64
		)
		if err := rows.Scan(&row.Position, &row.Example.ID, &row.Example.Hash, &row.Status, &row.Error, &row.PromptTokens,
			&row.CompletionTokens, &row.CostNanoUSD, &durationMs, &row.DetailHash,
			&row.Check, &row.Passed, &row.Side, &row.Label); err != nil {
			return err
		}
		row.Duration = time.Duration(durationMs) * time.Millisecond
		list = repositories.AppendTestResult(list, &row)
		return nil
	})
	return list, err
}

// insert adds rows with as few statements as MySQL allows. suffix goes after the values.
func insert(ctx context.Context, tx *sql.Tx, into string, rows [][]any, suffix string) error {
	for part := range slices.Chunk(rows, insertRows) {
		values := "(" + inPlaceholders(len(part[0])) + ")"
		//nolint:gosec // only fixed SQL is concatenated; values are bound as args
		query := into + " VALUES " + strings.Repeat(values+", ", len(part)-1) + values + suffix
		if _, err := tx.ExecContext(ctx, query, slices.Concat(part...)...); err != nil {
			return err
		}
	}
	return nil
}

func (r *TestSetRepository) tx(op string, do func(ctx context.Context, tx *sql.Tx) error) error {
	ctx := context.Background()
	return testSetError(op, withTx(ctx, r.db, func(tx *sql.Tx) error { return do(ctx, tx) }))
}

func (r *TestSetRepository) exec(op, query string, args ...any) (int64, error) {
	res, err := r.db.ExecContext(context.Background(), query, args...)
	if err != nil {
		return 0, testSetError(op, err)
	}
	n, err := res.RowsAffected()
	return n, testSetError(op, err)
}

func (r *TestSetRepository) deleteOne(op, query string, args ...any) error {
	n, err := r.exec(op, query, args...)
	if err == nil && n == 0 {
		return testset.ErrNotFound
	}
	return err
}

func (r *TestSetRepository) query(op, query string, args []any, each func(rows *sql.Rows) error) error {
	rows, err := r.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		return testSetError(op, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := each(rows); err != nil {
			return testSetError(op, err)
		}
	}
	return testSetError(op, rows.Err())
}

func testSetError(op string, err error) error {
	if err == nil || errors.Is(err, testset.ErrNotFound) {
		return err
	}
	return fmt.Errorf("mysql/testset: %s: %w", op, err)
}
