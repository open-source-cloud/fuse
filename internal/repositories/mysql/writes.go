package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	driver "github.com/go-sql-driver/mysql"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

// The statements of the writes that a run makes while it goes on. Writes of different runs can share
// them, so that many are stored with one commit (ADR-0103).
var (
	createRuns = &repositories.Insert{
		Head: `INSERT INTO workflows (workflow_id, schema_id, schema_version, state, output_ref, output_payload,
			environment, claimed_by, claimed_at, created_at, updated_at) VALUES `,
		Row: `(?, ?, (SELECT active_version FROM graph_schemas WHERE schema_id = ?), ?, ?, ?, ?, ?, IF(? IS NULL, NULL, NOW(6)), NOW(6), NOW(6))`,
	}
	createRunMetadata = &repositories.Insert{
		Head: `INSERT INTO run_metadata (workflow_id, name, value) VALUES `,
		Row:  `(?, ?, ?)`,
	}
	addEntries = &repositories.Insert{
		Head: `INSERT INTO journal_entries (workflow_id, sequence, entry_type, thread_id, function_node_id, exec_id, state,
			input_ref, result_ref, data_ref, input_payload, result_payload, data_payload, created_at) VALUES `,
		Row: `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
	}
	addParentThreads = &repositories.Insert{
		Head: `INSERT INTO journal_entry_parent_threads (workflow_id, sequence, position, parent_thread_id) VALUES `,
		Row:  `(?, ?, ?, ?)`,
	}
	saveTraces = &repositories.Insert{
		Head: `INSERT INTO execution_traces (workflow_id, schema_id, status, triggered_at, completed_at, duration, error, updated_at) VALUES `,
		Row:  `(?, ?, ?, ?, ?, ?, ?, NOW(6))`,
		Tail: ` AS new ON DUPLICATE KEY UPDATE
			status       = new.status,
			completed_at = new.completed_at,
			duration     = new.duration,
			error        = new.error,
			updated_at   = NOW(6)`,
	}
	// environment is set once at create and intentionally left out of the update clause: later saves
	// must not clobber the original scope (ADR-0031). A workflow that ended belongs to no node, so any
	// node can take a retry of it.
	saveRuns = &repositories.Insert{
		Head: `INSERT INTO workflows (workflow_id, schema_id, state, output_ref, output_payload, environment, created_at, updated_at) VALUES `,
		Row:  `(?, ?, ?, ?, ?, ?, NOW(6), NOW(6))`,
		Tail: ` AS new ON DUPLICATE KEY UPDATE
			state = new.state,
			output_ref = new.output_ref,
			output_payload = new.output_payload,
			claimed_by = CASE WHEN new.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_by END,
			claimed_at = CASE WHEN new.state IN ('finished', 'error', 'cancelled') THEN NULL ELSE workflows.claimed_at END,
			updated_at = NOW(6)`,
	}

	// writeOrder puts a workflow before the rows that refer to it.
	writeOrder = []*repositories.Insert{createRuns, createRunMetadata, addEntries, addParentThreads, saveTraces, saveRuns}
)

// maxInsertRows bounds the rows of one INSERT, so a long list does not pass max_allowed_packet.
const maxInsertRows = 200

// NewBatchWriter creates the BatchWriter that the repositories of db share.
func NewBatchWriter(db *sql.DB, lanes int) *repositories.BatchWriter {
	return repositories.NewBatchWriter(lanes, func(writes []repositories.Write) error {
		return commitWrites(context.Background(), db, writes...)
	}, wasRolledBack)
}

// saveWrite commits a write, through the batch writer when there is one.
func saveWrite(db *sql.DB, opts repositories.StoreOptions, write repositories.Write) error {
	var err error
	if opts.Writer != nil {
		err = opts.Writer.Write(write)
	} else {
		err = commitWrites(context.Background(), db, write)
	}
	if err != nil && !repositories.RefusedForItsData(err) {
		return fmt.Errorf("%w: %w", repositories.ErrUnavailable, err)
	}
	return err
}

// commitWrites stores all the writes or none.
func commitWrites(ctx context.Context, db *sql.DB, writes ...repositories.Write) error {
	inserts := repositories.JoinRows(writes, writeOrder, maxInsertRows)
	if len(inserts) == 1 {
		// One statement is atomic by itself, so it saves the round trips that open and commit a transaction.
		return withRetry(func() error { return insertJoined(ctx, db, inserts...) })
	}
	return withTx(ctx, db, func(tx *sql.Tx) error { return insertJoined(ctx, tx, inserts...) })
}

func insertJoined(ctx context.Context, db execer, inserts ...repositories.Rows) error {
	for _, rows := range inserts {
		count := len(rows.Values) / rows.Into.Columns()
		query := rows.Into.Head + strings.TrimSuffix(strings.Repeat(rows.Into.Row+", ", count), ", ") + rows.Into.Tail
		if _, err := db.ExecContext(ctx, query, rows.Values...); err != nil {
			return err
		}
	}
	return nil
}

// Errors of a server that stops, or that fails in the commit itself.
const (
	errServerShutdown = 1053
	errDuringCommit   = 1180
	errSessionKilled  = 3169
)

// wasRolledBack reports whether err is an answer of the server that the write was refused. After any
// other error, such as a lost connection, the write may have been stored.
func wasRolledBack(err error) bool {
	var mysqlErr *driver.MySQLError
	if !errors.As(err, &mysqlErr) {
		return false
	}
	switch mysqlErr.Number {
	case errServerShutdown, errDuringCommit, errSessionKilled:
		return false
	}
	return true
}
