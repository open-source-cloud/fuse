package mysql_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

// These tests run against a real MySQL 8 server. Set FUSE_TEST_MYSQL_DSN to enable them, e.g.
//
//	FUSE_TEST_MYSQL_DSN='fuse:fuse@tcp(localhost:3306)/fuse' go test ./internal/repositories/mysql/
//
// The database is migrated and every table is emptied before each test.

var allTables = []string{
	"debounce_events", "debounce_windows",
	"worker_tasks", "concurrency_slots", "concurrency_groups",
	"test_run_score_labels", "test_run_scores", "test_run_results", "test_runs",
	"test_set_examples", "test_set_checks", "test_sets",
	"journal_archives", "run_end_notices", "run_ends", "run_metadata", "ai_run_spend", "ai_daily_spend", "ai_daily_metadata_spend",
	"data_table_keys", "data_tables", "data_model_versions", "data_models",
	"agent_turns", "agent_tool_waits", "agent_tool_calls", "agent_runs", "agent_shared_state", "agent_session_state", "agent_session_events", "agent_sessions",
	"failure_notices", "workflow_failures", "approval_recipients", "approvals", "api_key_packages", "api_key_scopes", "api_keys", "workflow_signals",
	"credential_fields", "credentials", "environments", "secrets",
	"execution_trace_undos", "execution_trace_steps", "execution_traces", "idempotency_keys", "node_heartbeats",
	"package_functions", "package_tags", "packages", "awakeables",
	"graph_schema_versions", "graph_schema_nodes", "graph_schema_metadata", "graph_schema_tags",
	"schedule_runs", "schedule_backfills", "schedules",
	"graph_schemas", "journal_entry_parent_threads", "journal_entries", "sub_workflow_refs",
	"replay_batch_items", "replay_batch_kept_steps", "replay_batches", "execution_replays", "workflows",
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("FUSE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("FUSE_TEST_MYSQL_DSN not set; skipping MySQL integration test")
	}

	require.NoError(t, mysql.RunMigrations(dsn))
	db, err := mysql.Open(context.Background(), dsn, mysql.PoolOptions{MaxOpenConns: 5})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	ctx := context.Background()
	_, err = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0")
	require.NoError(t, err)
	for _, table := range allTables {
		_, err = conn.ExecContext(ctx, "TRUNCATE TABLE "+table)
		require.NoError(t, err)
	}
	_, err = conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 1")
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, "INSERT INTO environments (name, description) VALUES ('default', 'Default environment')")
	require.NoError(t, err)

	return db
}

// saveWorkflow stores the small test graph and a running workflow that uses it.
func saveWorkflow(t *testing.T, db *sql.DB, store objectstore.ObjectStore, id string) *workflow.Workflow {
	t.Helper()
	graph, err := workflow.NewGraph(mocks.SmallTestGraphSchema())
	require.NoError(t, err)
	require.NoError(t, mysql.NewGraphRepository(db, store).Save(graph))

	wf := workflow.New(pkgwf.ID(id), graph, "staging")
	wf.SetState(workflow.StateRunning)
	require.NoError(t, mysql.NewWorkflowRepository(db, store).Save(wf))
	return wf
}
