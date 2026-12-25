package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestTestSetRepository(t *testing.T) {
	repotest.TestSets(t, mysql.NewTestSetRepository(openTestDB(t)))
}
