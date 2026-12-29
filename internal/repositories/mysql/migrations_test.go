package mysql_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
)

func TestMigrationsAreIdempotent(t *testing.T) {
	openTestDB(t)

	err := mysql.RunMigrations(os.Getenv("FUSE_TEST_MYSQL_DSN"))

	assert.NoError(t, err)
}

func TestRunMigrations_LeavesADatabaseOfANewerVersionAsItIs(t *testing.T) {
	db := openTestDB(t)
	dsn := os.Getenv("FUSE_TEST_MYSQL_DSN")
	var version int
	require.NoError(t, db.QueryRow("SELECT version FROM schema_migrations").Scan(&version))
	set := func(version int, dirty bool) {
		_, err := db.Exec("UPDATE schema_migrations SET version = ?, dirty = ?", version, dirty)
		require.NoError(t, err)
	}
	t.Cleanup(func() { set(version, false) })
	set(version+1, false)

	require.NoError(t, mysql.RunMigrations(dsn))

	var after int
	require.NoError(t, db.QueryRow("SELECT version FROM schema_migrations").Scan(&after))
	assert.Equal(t, version+1, after)

	set(version+1, true)
	assert.ErrorContains(t, mysql.RunMigrations(dsn), "did not finish")
}

func TestRunMigrations_LeavesNoConnectionOpen(t *testing.T) {
	db := openTestDB(t)
	connected := func() int {
		var name string
		var count int
		require.NoError(t, db.QueryRow("SHOW GLOBAL STATUS LIKE 'Threads_connected'").Scan(&name, &count))
		return count
	}
	before := connected()

	for range 10 {
		require.NoError(t, mysql.RunMigrations(os.Getenv("FUSE_TEST_MYSQL_DSN")))
	}

	// The server takes a moment to forget a closed connection.
	require.Eventually(t, func() bool { return connected() <= before+2 }, 5*time.Second, 50*time.Millisecond)
}
