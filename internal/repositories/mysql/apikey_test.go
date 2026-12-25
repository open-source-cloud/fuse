package mysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
)

func TestAPIKeyRepository_ScopesAreStoredAsRows(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewAPIKeyRepository(db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(time.Hour)

	require.NoError(t, repo.Save(&auth.APIKey{ID: "k1", Name: "ci", Hash: "h1",
		Scopes: []auth.Scope{auth.ScopeAdmin, auth.ScopeRead}, CreatedAt: now}))
	require.NoError(t, repo.Save(&auth.APIKey{ID: "k2", Name: "bot", Hash: "h2", CreatedAt: now.Add(time.Second)}))
	require.NoError(t, repo.Save(&auth.APIKey{ID: "k1", Name: "ci-renamed", Hash: "ignored",
		Scopes: []auth.Scope{auth.ScopeWrite, auth.ScopeRead}, CreatedAt: now, ExpiresAt: &expires}))
	k1, err := repo.FindByID("k1")
	require.NoError(t, err)
	all, err := repo.FindAll()
	require.NoError(t, err)

	var scopeRows int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM api_key_scopes").Scan(&scopeRows))
	assert.Equal(t, "ci-renamed", k1.Name)
	assert.Equal(t, "h1", k1.Hash, "the hash never changes")
	assert.Equal(t, []auth.Scope{auth.ScopeRead, auth.ScopeWrite}, k1.Scopes)
	assert.Equal(t, now, k1.CreatedAt)
	assert.Equal(t, expires, *k1.ExpiresAt)
	assert.Nil(t, k1.RevokedAt)
	assert.Equal(t, 2, scopeRows)
	require.Len(t, all, 2)
	assert.Equal(t, "k2", all[0].ID, "newest first")
	assert.Equal(t, []auth.Scope{}, all[0].Scopes)
	assert.Equal(t, []auth.Scope{auth.ScopeRead, auth.ScopeWrite}, all[1].Scopes)
}

func TestAPIKeyRepository_RevokeAndTouch(t *testing.T) {
	db := openTestDB(t)
	repo := mysql.NewAPIKeyRepository(db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, repo.Save(&auth.APIKey{ID: "k1", Name: "ci", Hash: "h", Scopes: []auth.Scope{auth.ScopeRead}, CreatedAt: now}))

	require.NoError(t, repo.TouchLastUsed("k1", now))
	require.NoError(t, repo.Revoke("k1", now))
	require.NoError(t, repo.Revoke("k1", now.Add(time.Hour)))
	found, err := repo.FindByID("k1")
	require.NoError(t, err)

	assert.Equal(t, now, *found.LastUsedAt)
	assert.Equal(t, now, *found.RevokedAt, "the first revocation time is kept")
	_, err = repo.FindByID("missing")
	assert.ErrorIs(t, err, repositories.ErrAPIKeyNotFound)
	assert.ErrorIs(t, repo.Revoke("missing", now), repositories.ErrAPIKeyNotFound)
}

func TestAPIKeyRepository_PackagesOfAWorkerKey(t *testing.T) {
	repo := mysql.NewAPIKeyRepository(openTestDB(t))
	key := &auth.APIKey{ID: "k1", Name: "erp", Hash: "h", Scopes: []auth.Scope{auth.ScopeWorker},
		Packages: []string{"acme/crm", "acme/erp"}, CreatedAt: time.Now().UTC()}
	require.NoError(t, repo.Save(key))

	key.Packages = []string{"acme/erp"}
	require.NoError(t, repo.Save(key))
	found, err := repo.FindByID("k1")
	require.NoError(t, err)
	all, err := repo.FindAll()
	require.NoError(t, err)

	assert.Equal(t, []string{"acme/erp"}, found.Packages)
	assert.Equal(t, []string{"acme/erp"}, all[0].Packages)
}
