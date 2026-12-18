package mysql_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
)

func TestMigrationsAreIdempotent(t *testing.T) {
	openTestDB(t)

	err := mysql.RunMigrations(os.Getenv("FUSE_TEST_MYSQL_DSN"))

	assert.NoError(t, err)
}
