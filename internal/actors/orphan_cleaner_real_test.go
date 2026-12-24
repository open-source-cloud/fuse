package actors

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOrphanCleaner_RealBucketAndDatabase sweeps a bucket of its own against the database of a
// running stack that has executions. `make e2e-orphans` runs it after the e2e suite. FUSE_TEST_ORPHANS_DSN
// is a postgres:// URL or a MySQL DSN.
func TestOrphanCleaner_RealBucketAndDatabase(t *testing.T) {
	dsn := os.Getenv("FUSE_TEST_ORPHANS_DSN")
	if dsn == "" {
		t.Skip("FUSE_TEST_ORPHANS_DSN not set")
	}
	const newest = "SELECT workflow_id FROM workflows ORDER BY created_at DESC LIMIT 150"
	var repo repositories.OrphanRepository
	var rows []string
	if strings.HasPrefix(dsn, "postgres://") {
		pool, err := pgxpool.New(t.Context(), dsn)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		found, err := pool.Query(t.Context(), newest)
		require.NoError(t, err)
		rows, err = pgx.CollectRows(found, pgx.RowTo[string])
		require.NoError(t, err)
		repo = postgres.NewOrphanRepository(pool)
	} else {
		db, err := sql.Open("mysql", dsn)
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		found, err := db.QueryContext(t.Context(), newest)
		require.NoError(t, err)
		for found.Next() {
			var id string
			require.NoError(t, found.Scan(&id))
			rows = append(rows, id)
		}
		require.NoError(t, found.Err())
		repo = mysql.NewOrphanRepository(db)
	}
	require.NotEmpty(t, rows, "run the e2e suite first")
	objects, err := objectstore.NewS3ObjectStore(t.Context(), objectstore.S3Config{
		Endpoint: os.Getenv("FUSE_TEST_S3_ENDPOINT"), Bucket: "fuse-orphans-test", Region: "us-east-1",
		AccessKey: os.Getenv("FUSE_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("FUSE_TEST_S3_SECRET_KEY"),
	})
	require.NoError(t, err)
	write := func(id string) string {
		key := "workflows/" + id + "/output.json"
		require.NoError(t, objects.Put(context.Background(), key, []byte("{}")))
		return key
	}
	kept, gone := make([]string, 0, len(rows)), make([]string, 0, cleanupBatchSize+5)
	for _, id := range rows {
		kept = append(kept, write(id))
	}
	for range cleanupBatchSize + 5 {
		gone = append(gone, write(uuid.NewString()))
	}

	assert.Zero(t, sweep(t, repo, objects, time.Hour), "what was just written stays")
	assert.Equal(t, len(gone), sweep(t, repo, objects, time.Nanosecond))

	for _, key := range kept {
		exists, err := objects.Exists(context.Background(), key)
		require.NoError(t, err)
		assert.True(t, exists, key)
	}
	for _, key := range gone {
		exists, err := objects.Exists(context.Background(), key)
		require.NoError(t, err)
		assert.False(t, exists, key)
	}
	assert.Zero(t, sweep(t, repo, objects, time.Nanosecond), "a second search finds nothing")
}
