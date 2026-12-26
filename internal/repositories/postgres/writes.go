package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// The statements of the writes that a run makes while it goes on. Writes of different runs can share
// them, so that many are stored with one commit (ADR-0103).
var (
	createRuns = &repositories.Insert{
		Head: `INSERT INTO workflows (workflow_id, schema_id, schema_version, state, output_ref, output_payload,
			environment, claimed_by, claimed_at, created_at, updated_at) VALUES `,
		Row: `(?, ?, (SELECT active_version FROM graph_schemas WHERE schema_id = ?::varchar), ?, ?, ?, ?, ?, CASE WHEN ?::varchar IS NULL THEN NULL ELSE NOW() END, NOW(), NOW())`,
	}
	createRunMetadata = &repositories.Insert{
		Head: `INSERT INTO run_metadata (workflow_id, name, value) VALUES `,
		Row:  `(?, ?, ?)`,
	}
	addEntries = &repositories.Insert{
		Head: `INSERT INTO journal_entries (workflow_id, sequence, entry_type, thread_id, function_node_id, exec_id, state, parent_threads,
			input_ref, result_ref, data_ref, input_payload, result_payload, data_payload, created_at) VALUES `,
		Row: `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	}
	saveTraces = &repositories.Insert{
		Head: `INSERT INTO execution_traces (workflow_id, schema_id, status, triggered_at, completed_at, duration, error, updated_at) VALUES `,
		Row:  `(?, ?, ?, ?, ?, ?, ?, NOW())`,
		Tail: ` ON CONFLICT (workflow_id) DO UPDATE SET
			status       = EXCLUDED.status,
			completed_at = EXCLUDED.completed_at,
			duration     = EXCLUDED.duration,
			error        = EXCLUDED.error,
			updated_at   = NOW()`,
	}
	// environment is set once at create and intentionally left out of the update clause: later saves
	// must not clobber the original scope (ADR-0031). A workflow that ended belongs to no node, so any
	// node can take a retry of it.
	saveRuns = &repositories.Insert{
		Head: `INSERT INTO workflows (workflow_id, schema_id, state, output_ref, output_payload, environment, created_at, updated_at) VALUES `,
		Row:  `(?, ?, ?, ?, ?, ?, NOW(), NOW())`,
		Tail: ` ON CONFLICT (workflow_id) DO UPDATE SET
			state = EXCLUDED.state,
			output_ref = EXCLUDED.output_ref,
			output_payload = EXCLUDED.output_payload,
			claimed_by = CASE WHEN EXCLUDED.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_by END,
			claimed_at = CASE WHEN EXCLUDED.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_at END,
			updated_at = NOW()`,
	}

	// writeOrder puts a workflow before the rows that refer to it.
	writeOrder = []*repositories.Insert{createRuns, createRunMetadata, addEntries, saveTraces, saveRuns}
)

// maxInsertRows bounds the rows of one INSERT, because a statement has at most 65,535 parameters.
const maxInsertRows = 200

// NewBatchWriter creates the BatchWriter that the repositories of pool share.
func NewBatchWriter(pool *pgxpool.Pool, lanes int) *repositories.BatchWriter {
	return repositories.NewBatchWriter(lanes, func(writes []repositories.Write) error {
		return commitWrites(context.Background(), pool, writes...)
	}, wasRolledBack)
}

// saveWrite commits a write, through the batch writer when there is one.
func saveWrite(pool *pgxpool.Pool, opts repositories.StoreOptions, write repositories.Write) error {
	var err error
	if opts.Writer != nil {
		err = opts.Writer.Write(write)
	} else {
		err = commitWrites(context.Background(), pool, write)
	}
	if err != nil && !repositories.RefusedForItsData(err) {
		return fmt.Errorf("%w: %w", repositories.ErrUnavailable, err)
	}
	return err
}

// commitWrites stores all the writes or none.
func commitWrites(ctx context.Context, pool *pgxpool.Pool, writes ...repositories.Write) error {
	inserts := repositories.JoinRows(writes, writeOrder, maxInsertRows)
	if len(inserts) == 1 {
		// One statement is atomic by itself, so it saves the round trips that open and commit a transaction.
		return insertJoined(ctx, pool, inserts...)
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return insertJoined(ctx, tx, inserts...) })
}

func insertJoined(ctx context.Context, db execer, inserts ...repositories.Rows) error {
	for _, rows := range inserts {
		count := len(rows.Values) / rows.Into.Columns()
		query := rows.Into.Head + numbered(strings.TrimSuffix(strings.Repeat(rows.Into.Row+", ", count), ", ")) + rows.Into.Tail
		if _, err := db.Exec(ctx, query, rows.Values...); err != nil {
			return err
		}
	}
	return nil
}

// numbered turns each "?" into "$1", "$2" and so on.
func numbered(query string) string {
	var b strings.Builder
	parts := strings.Split(query, "?")
	for i, part := range parts[:len(parts)-1] {
		b.WriteString(part)
		b.WriteString("$")
		b.WriteString(strconv.Itoa(i + 1))
	}
	b.WriteString(parts[len(parts)-1])
	return b.String()
}

// wasRolledBack reports whether err is an answer of the server that the write was refused. After any
// other error, such as a lost connection or a server that stops, the write may have been stored.
func wasRolledBack(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.SeverityUnlocalized == "ERROR"
}
