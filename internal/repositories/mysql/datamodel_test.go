package mysql_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/repotest"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

func TestDataModelRepository(t *testing.T) {
	repotest.DataModels(t, mysql.NewDataModelRepository(openTestDB(t), objectstore.NewMemoryObjectStore()))
}
