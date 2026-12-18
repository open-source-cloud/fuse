package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestEnvironmentRepository_DefaultEnvironmentAndUpsert(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewEnvironmentRepository(db)

	require.NoError(t, repo.Save(pkgwf.NewEnvironment("prod", "Production")))
	require.NoError(t, repo.Save(pkgwf.NewEnvironment("prod", "Live")))
	envs, err := repo.FindAll()
	require.NoError(t, err)
	prod, err := repo.FindByID("prod")
	require.NoError(t, err)

	require.Len(t, envs, 2)
	assert.Equal(t, "default", envs[0].Name)
	assert.Equal(t, "Live", prod.Description)
	require.NoError(t, repo.Delete("prod"))
	_, err = repo.FindByID("prod")
	assert.ErrorIs(t, err, repositories.ErrEnvironmentNotFound)
}
