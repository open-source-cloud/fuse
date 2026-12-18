package mysql_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestCredentialRepository_FieldsAreStoredAsRows(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewCredentialRepository(db)

	require.NoError(t, repo.Save(pkgwf.NewCredential("github", "api-key", "GitHub", []string{"token", "baseUrl"})))
	require.NoError(t, repo.Save(pkgwf.NewCredential("empty", "basic", "", nil)))
	require.NoError(t, repo.Save(pkgwf.NewCredential("github", "api-key", "GitHub", []string{"token"})))
	github, err := repo.FindByID("github")
	require.NoError(t, err)
	empty, err := repo.FindByID("empty")
	require.NoError(t, err)
	all, err := repo.FindAll()
	require.NoError(t, err)

	var fieldRows int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM credential_fields").Scan(&fieldRows))
	assert.Equal(t, []string{"token"}, github.Fields)
	assert.Equal(t, []string{}, empty.Fields)
	assert.Equal(t, 1, fieldRows)
	require.Len(t, all, 2)
	assert.Equal(t, []string{}, all[0].Fields)

	require.NoError(t, repo.Delete("github"))
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM credential_fields").Scan(&fieldRows))
	assert.Equal(t, 0, fieldRows)
}
