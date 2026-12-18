package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/transport"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestPackageRepository_SaveFindDelete(t *testing.T) {
	db := openTestDB(t)
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewPackageRepository(db, store)
	pkg := pkgwf.NewPackage("acme/tools",
		pkgwf.NewFunction("fetch", pkgwf.FunctionMetadata{Transport: transport.HTTP}, nil))
	pkg.Tags = map[string]string{"team": "core"}

	require.NoError(t, repo.Save(pkg))
	require.NoError(t, repo.Save(pkg))
	found, err := repo.FindByID("acme/tools")
	require.NoError(t, err)
	all, err := repo.FindAll()
	require.NoError(t, err)

	assert.Equal(t, "acme/tools", found.ID)
	assert.Len(t, all, 1)
	require.NoError(t, repo.Delete("acme/tools"))
	_, err = repo.FindByID("acme/tools")
	assert.ErrorIs(t, err, repositories.ErrPackageNotFound)
}
