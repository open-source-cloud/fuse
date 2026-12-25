//go:build functional

package functional_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const functionalSchema = "fuse_functional"

// testDSN reads DB_POSTGRES_DSN from the environment.
func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("DB_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("DB_POSTGRES_DSN not set, skipping postgres functional tests")
	}
	return dsn
}

// withSearchPath appends search_path to the DSN so all operations target the test schema.
func withSearchPath(dsn, schema string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// setupTestPool creates the fuse_functional schema, runs migrations into it,
// truncates all tables, and returns a pool scoped to that schema.
func setupTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	baseDSN := testDSN(t)

	// Connect with the base DSN first to create the schema
	basePool, err := pgxpool.New(context.Background(), baseDSN)
	require.NoError(t, err)
	require.NoError(t, basePool.Ping(context.Background()))

	_, err = basePool.Exec(context.Background(), fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", functionalSchema))
	require.NoError(t, err)
	basePool.Close()

	// Now connect with search_path set to the test schema
	schemaDSN := withSearchPath(baseDSN, functionalSchema)

	pool, err := pgxpool.New(context.Background(), schemaDSN)
	require.NoError(t, err)
	require.NoError(t, pool.Ping(context.Background()))

	// Run migrations into the test schema
	require.NoError(t, postgres.RunMigrations(schemaDSN))

	// Truncate all tables for a clean slate (respects FK order via CASCADE)
	_, err = pool.Exec(context.Background(), `
		TRUNCATE TABLE
			debounce_events,
			debounce_windows,
			workflow_signals,
			concurrency_slots,
			concurrency_groups,
			test_sets,
			ai_daily_spend,
			ai_daily_metadata_spend,
			journal_entries,
			sub_workflow_refs,
			awakeables,
			agent_sessions,
			agent_shared_state,
			agent_runs,
			approval_recipients,
			approvals,
			failure_notices,
			workflow_failures,
			node_heartbeats,
			graph_schema_nodes,
			graph_schema_metadata,
			graph_schema_tags,
			package_functions,
			package_tags,
			replay_batches,
			workflows,
			graph_schemas,
			packages,
			data_models,
			data_tables
		CASCADE
	`)
	require.NoError(t, err)

	t.Cleanup(func() { pool.Close() })
	return pool
}

// testObjectStore returns a memory object store for test payloads.
func testObjectStore() objectstore.ObjectStore {
	return objectstore.NewMemoryObjectStore()
}

// pgEnsureWorkflow returns an ensureWorkflowFn that inserts a stub workflow for FK constraints.
func pgEnsureWorkflow(wfRepo repositories.WorkflowRepository, graphRepo repositories.GraphRepository) ensureWorkflowFn {
	return func(t *testing.T, workflowID string) {
		t.Helper()
		wf := newTestWorkflowWithID(t, workflow.ID(workflowID))
		require.NoError(t, graphRepo.Save(wf.Graph()))
		require.NoError(t, wfRepo.Save(wf))
	}
}

// pgEnsureGraph returns an ensureGraphFn that saves the graph schema to the DB.
func pgEnsureGraph(graphRepo repositories.GraphRepository) ensureGraphFn {
	return func(t *testing.T, wf *internalworkflow.Workflow) {
		t.Helper()
		require.NoError(t, graphRepo.Save(wf.Graph()))
	}
}

// --- Postgres Graph Repository ---

func TestPostgresGraphRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	contractTestGraphRepository(t, func() repositories.GraphRepository {
		return postgres.NewGraphRepository(pool, store)
	}, func() {
		_, err := pool.Exec(context.Background(),
			"TRUNCATE TABLE graph_schema_nodes, graph_schema_metadata, graph_schema_tags, graph_schemas CASCADE")
		require.NoError(t, err)
	})
}

func TestPostgresGraphRepository_SchemaState(t *testing.T) {
	repotest.SchemaState(t, postgres.NewGraphRepository(setupTestPool(t), testObjectStore()))
}

// --- Postgres Journal Repository ---

func TestPostgresJournalRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graphRepo := postgres.NewGraphRepository(pool, store)
	wfRepo := postgres.NewWorkflowRepository(pool, store)

	contractTestJournalRepository(t, func() repositories.JournalRepository {
		return postgres.NewJournalRepository(pool, store)
	}, pgEnsureWorkflow(wfRepo, graphRepo))
}

// --- Postgres Workflow Repository ---

func TestPostgresWorkflowRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graphRepo := postgres.NewGraphRepository(pool, store)
	contractTestWorkflowRepository(t, func() repositories.WorkflowRepository {
		return postgres.NewWorkflowRepository(pool, store)
	}, pgEnsureGraph(graphRepo), func() {
		// Per-subtest reset: newRepo() shares one DB, unlike MemoryWorkflowRepository.
		_, err := pool.Exec(context.Background(),
			`TRUNCATE TABLE journal_entries, sub_workflow_refs, awakeables, node_heartbeats,
			 graph_schema_nodes, graph_schema_metadata, graph_schema_tags,
			 workflows, graph_schemas CASCADE`)
		require.NoError(t, err)
	})
}

func TestPostgresWorkflowRepository_SubWorkflow_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graphRepo := postgres.NewGraphRepository(pool, store)
	contractTestWorkflowSubWorkflowRefs(t, func() repositories.WorkflowRepository {
		return postgres.NewWorkflowRepository(pool, store)
	}, pgEnsureGraph(graphRepo))
}

// --- Postgres Package Repository ---

func TestPostgresPackageRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	contractTestPackageRepository(t, func() repositories.PackageRepository {
		return postgres.NewPackageRepository(pool, store)
	}, func() {
		_, err := pool.Exec(context.Background(),
			"TRUNCATE TABLE package_functions, package_tags, packages CASCADE")
		require.NoError(t, err)
	})
}

func TestPostgresPackageRepository_FindAll_LeavesOutAPackageWithoutDefinition(t *testing.T) {
	pool := setupTestPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, "TRUNCATE TABLE package_functions, package_tags, packages CASCADE")
	require.NoError(t, err)
	store := objectstore.NewMemoryObjectStore()
	repo := postgres.NewPackageRepository(pool, store)
	for _, id := range []string{"lost", "kept"} {
		require.NoError(t, repo.Save(workflow.NewPackage(id, workflow.NewFunction("fn", workflow.FunctionMetadata{Transport: transport.HTTP}, nil))))
	}
	require.NoError(t, store.Delete(ctx, "packages/lost/definition.json"))

	all, err := repo.FindAll()

	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "kept", all[0].ID)
}

func TestPostgresGraphService_Upsert_RepairsASchemaWithoutDefinition(t *testing.T) {
	pool := setupTestPool(t)
	_, err := pool.Exec(context.Background(), "TRUNCATE TABLE graph_schemas CASCADE")
	require.NoError(t, err)
	serviceOn := func(store objectstore.ObjectStore) services.GraphService {
		registry := packages.NewPackageRegistry()
		internal := packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil)
		packageService := services.NewPackageService(repositories.NewMemoryPackageRepository(), registry, internal)
		require.NoError(t, packageService.RegisterInternalPackages())
		return services.NewGraphService(postgres.NewGraphRepository(pool, store), registry)
	}
	schema := mocks.SmallTestGraphSchema()
	_, err = serviceOn(objectstore.NewMemoryObjectStore()).Upsert(schema.ID, schema)
	require.NoError(t, err)

	afterRestart := serviceOn(objectstore.NewMemoryObjectStore())
	_, err = afterRestart.FindByID(schema.ID)
	require.ErrorIs(t, err, objectstore.ErrObjectNotFound)
	_, err = afterRestart.Upsert(schema.ID, schema)
	require.NoError(t, err)

	graph, err := afterRestart.FindByID(schema.ID)
	require.NoError(t, err)
	require.Equal(t, schema.ID, graph.ID())
	versions, err := afterRestart.ListVersions(schema.ID)
	require.NoError(t, err)
	require.Len(t, versions, 1)
	require.Equal(t, 2, versions[0].Version)
}

// --- Postgres Environment Repository ---

func TestPostgresEnvironmentRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	contractTestEnvironmentRepository(t, func() repositories.EnvironmentRepository {
		return postgres.NewEnvironmentRepository(pool)
	}, func() {
		// Keep the migration-seeded 'default' row; clear everything else for a clean slate.
		_, err := pool.Exec(context.Background(),
			"DELETE FROM environments WHERE name <> 'default'")
		require.NoError(t, err)
	})
}

// --- Postgres Credential Repository ---

func TestPostgresCredentialRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	contractTestCredentialRepository(t, func() repositories.CredentialRepository {
		return postgres.NewCredentialRepository(pool)
	}, func() {
		_, err := pool.Exec(context.Background(), "TRUNCATE TABLE credentials")
		require.NoError(t, err)
	})
}

// --- Postgres Claim Repository ---

func TestPostgresClaimRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graphRepo := postgres.NewGraphRepository(pool, store)
	wfRepo := postgres.NewWorkflowRepository(pool, store)
	contractTestClaimRepository(t,
		func() repositories.ClaimRepository {
			return postgres.NewClaimRepository(pool, 30*time.Second)
		},
		wfRepo, graphRepo, pool,
		func() {
			_, err := pool.Exec(context.Background(),
				`TRUNCATE TABLE journal_entries, sub_workflow_refs, awakeables, node_heartbeats,
				 graph_schema_nodes, graph_schema_metadata, graph_schema_tags,
				 workflows, graph_schemas CASCADE`)
			require.NoError(t, err)
		},
	)
}

// --- Postgres Awakeable Repository ---

func TestPostgresAwakeableRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	store := testObjectStore()
	graphRepo := postgres.NewGraphRepository(pool, store)
	wfRepo := postgres.NewWorkflowRepository(pool, store)

	contractTestAwakeableRepository(t, func() repositories.AwakeableRepository {
		return postgres.NewAwakeableRepository(pool, store)
	}, wfRepo, graphRepo)
}

func TestPostgresDataModelRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	repotest.DataModels(t, postgres.NewDataModelRepository(pool, objectstore.NewMemoryObjectStore()))
}

func TestPostgresDataTableRepository_Contract(t *testing.T) {
	repotest.DataTables(t, postgres.NewDataTableRepository(setupTestPool(t)))
}

func TestPostgresRunMigrations_LeavesADatabaseOfANewerVersionAsItIs(t *testing.T) {
	pool := setupTestPool(t)
	dsn := withSearchPath(testDSN(t), functionalSchema)
	ctx := context.Background()
	var version int
	require.NoError(t, pool.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&version))
	set := func(version int, dirty bool) {
		_, err := pool.Exec(ctx, "UPDATE schema_migrations SET version = $1, dirty = $2", version, dirty)
		require.NoError(t, err)
	}
	t.Cleanup(func() { set(version, false) })
	set(version+1, false)

	require.NoError(t, postgres.RunMigrations(dsn))

	var after int
	require.NoError(t, pool.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&after))
	require.Equal(t, version+1, after)

	set(version+1, true)
	require.ErrorContains(t, postgres.RunMigrations(dsn), "did not finish")
}
