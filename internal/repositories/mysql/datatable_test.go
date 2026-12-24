package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
)

func TestDataTableRepository(t *testing.T) {
	repotest.DataTables(t, mysql.NewDataTableRepository(openTestDB(t)))
}
