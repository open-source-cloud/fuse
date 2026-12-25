//go:build functional

package functional_test

import (
	"context"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostgresAPIKeyRepository_Contract(t *testing.T) {
	pool := setupTestPool(t)
	_, err := pool.Exec(context.Background(), `TRUNCATE TABLE api_keys CASCADE`)
	require.NoError(t, err)
	repo := postgres.NewAPIKeyRepository(pool)

	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(24 * time.Hour)
	key := &auth.APIKey{
		ID:        "0123456789ab",
		Name:      "ci",
		Hash:      auth.HashKey("fuse_0123456789ab_secret"),
		Scopes:    []auth.Scope{auth.ScopeRead, auth.ScopeWrite},
		CreatedAt: now,
		ExpiresAt: &expires,
	}

	t.Run("Save and FindByID round-trip", func(t *testing.T) {
		require.NoError(t, repo.Save(key))
		found, err := repo.FindByID(key.ID)
		require.NoError(t, err)
		assert.Equal(t, key.Name, found.Name)
		assert.Equal(t, key.Hash, found.Hash)
		assert.Equal(t, key.Scopes, found.Scopes)
		assert.True(t, key.CreatedAt.Equal(found.CreatedAt))
		require.NotNil(t, found.ExpiresAt)
		assert.True(t, expires.Equal(*found.ExpiresAt))
		assert.Nil(t, found.LastUsedAt)
		assert.Nil(t, found.RevokedAt)
	})

	t.Run("TouchLastUsed and Revoke keep the first revocation", func(t *testing.T) {
		require.NoError(t, repo.TouchLastUsed(key.ID, now))
		require.NoError(t, repo.Revoke(key.ID, now))
		require.NoError(t, repo.Revoke(key.ID, now.Add(time.Hour)))
		found, err := repo.FindByID(key.ID)
		require.NoError(t, err)
		require.NotNil(t, found.LastUsedAt)
		require.NotNil(t, found.RevokedAt)
		assert.True(t, now.Equal(*found.RevokedAt))
	})

	t.Run("FindAll lists keys", func(t *testing.T) {
		keys, err := repo.FindAll()
		require.NoError(t, err)
		assert.Len(t, keys, 1)
	})

	t.Run("the packages of a worker key", func(t *testing.T) {
		worker := *key
		worker.ID, worker.Scopes, worker.Packages = "worker", []auth.Scope{auth.ScopeWorker}, []string{"acme/crm", "acme/erp"}
		require.NoError(t, repo.Save(&worker))
		require.NoError(t, repo.Save(&worker))
		found, err := repo.FindByID("worker")
		require.NoError(t, err)
		assert.Equal(t, worker.Scopes, found.Scopes)
		assert.Equal(t, worker.Packages, found.Packages)
		keys, err := repo.FindAll()
		require.NoError(t, err)
		assert.Len(t, keys, 2)
	})

	t.Run("missing keys", func(t *testing.T) {
		_, err := repo.FindByID("missing")
		assert.ErrorIs(t, err, repositories.ErrAPIKeyNotFound)
		assert.ErrorIs(t, repo.Revoke("missing", now), repositories.ErrAPIKeyNotFound)
	})
}
