package repositories_test

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemoryAPIKeyRepository(t *testing.T) {
	repo := repositories.NewMemoryAPIKeyRepository()
	now := time.Now().UTC()
	key := &auth.APIKey{ID: "k1", Name: "ci", Hash: "h", Scopes: []auth.Scope{auth.ScopeRead}, CreatedAt: now}
	require.NoError(t, repo.Save(key))

	key.Scopes[0] = auth.ScopeAdmin
	found, err := repo.FindByID("k1")
	require.NoError(t, err)
	assert.Equal(t, []auth.Scope{auth.ScopeRead}, found.Scopes, "stored keys are copies")

	require.NoError(t, repo.TouchLastUsed("k1", now))
	require.NoError(t, repo.Revoke("k1", now))
	later := now.Add(time.Hour)
	require.NoError(t, repo.Revoke("k1", later))
	found, err = repo.FindByID("k1")
	require.NoError(t, err)
	assert.Equal(t, now, *found.LastUsedAt)
	assert.Equal(t, now, *found.RevokedAt, "the first revocation time is kept")

	all, err := repo.FindAll()
	require.NoError(t, err)
	assert.Len(t, all, 1)

	_, err = repo.FindByID("missing")
	assert.ErrorIs(t, err, repositories.ErrAPIKeyNotFound)
	assert.ErrorIs(t, repo.Revoke("missing", now), repositories.ErrAPIKeyNotFound)
}
