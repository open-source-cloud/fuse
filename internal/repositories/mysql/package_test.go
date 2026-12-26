package mysql_test

import (
	"context"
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
		pkgwf.NewFunction("fetch", pkgwf.FunctionMetadata{Transport: transport.HTTP}, nil),
		pkgwf.NewFunction("query", pkgwf.FunctionMetadata{Transport: transport.Pull}, nil))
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

func TestPackageRepository_FindAll_LeavesOutAPackageWithoutDefinition(t *testing.T) {
	store := objectstore.NewMemoryObjectStore()
	repo := mysql.NewPackageRepository(openTestDB(t), store)
	for _, id := range []string{"acme/lost", "acme/tools"} {
		require.NoError(t, repo.Save(pkgwf.NewPackage(id,
			pkgwf.NewFunction("fetch", pkgwf.FunctionMetadata{Transport: transport.HTTP}, nil))))
	}
	require.NoError(t, store.Delete(context.Background(), "packages/acme/lost/definition.json"))

	all, err := repo.FindAll()

	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "acme/tools", all[0].ID)
}

func TestPackageRepository_UpdatedAt_ChangesWithEachSave(t *testing.T) {
	repo := mysql.NewPackageRepository(openTestDB(t), objectstore.NewMemoryObjectStore())
	pkg := pkgwf.NewPackage("acme/tools",
		pkgwf.NewFunction("fetch", pkgwf.FunctionMetadata{Transport: transport.HTTP}, nil))
	require.NoError(t, repo.Save(pkg))
	first, err := repo.UpdatedAt()
	require.NoError(t, err)
	require.NoError(t, repo.Save(pkg))
	second, err := repo.UpdatedAt()
	require.NoError(t, err)

	require.Contains(t, first, "acme/tools")
	assert.True(t, second["acme/tools"].After(first["acme/tools"]))
}

func TestPackageRepository_Delete_KeepsTheDefinitionOfABuiltInPackage(t *testing.T) {
	repo := mysql.NewPackageRepository(openTestDB(t), objectstore.NewMemoryObjectStore())
	for _, id := range []string{"logic", "fuse/pkg/logic"} {
		require.NoError(t, repo.Save(pkgwf.NewPackage(id, pkgwf.NewFunction("sum", pkgwf.FunctionMetadata{Transport: transport.HTTP}, nil))))
	}

	require.NoError(t, repo.Delete("logic"))

	_, err := repo.FindByID("fuse/pkg/logic")
	assert.NoError(t, err)
}
