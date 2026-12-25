package services_test

import (
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newAPIKeyService(adminKey string) (services.APIKeyService, *repositories.MemoryAPIKeyRepository) {
	repo := repositories.NewMemoryAPIKeyRepository()
	cfg := &config.Config{}
	cfg.APIAuth.AdminKey = adminKey
	return services.NewAPIKeyService(repo, cfg), repo
}

func TestAPIKeyService_CreateThenAuthenticate(t *testing.T) {
	// Arrange
	svc, repo := newAPIKeyService("")
	plaintext, created, err := svc.Create("ci", []auth.Scope{auth.ScopeWrite}, nil)
	require.NoError(t, err)

	// Act
	key, err := svc.Authenticate(plaintext)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, created.ID, key.ID)
	assert.True(t, key.Allows(auth.ScopeRead))
	stored, err := repo.FindByID(created.ID)
	require.NoError(t, err)
	assert.NotContains(t, stored.Hash, plaintext, "the plaintext must not be stored")
	assert.NotNil(t, stored.LastUsedAt, "a successful authentication records last use")
}

func TestAPIKeyService_AuthenticateRejectsInvalidKeys(t *testing.T) {
	svc, _ := newAPIKeyService("")
	plaintext, created, err := svc.Create("ci", nil, nil)
	require.NoError(t, err)
	past := time.Now().Add(-time.Hour)
	expiredPlaintext, _, err := svc.Create("expired", nil, &past)
	require.NoError(t, err)
	tampered := plaintext[:len(plaintext)-1] + "x"
	if strings.HasSuffix(plaintext, "x") {
		tampered = plaintext[:len(plaintext)-1] + "y"
	}

	for name, value := range map[string]string{
		"empty":     "",
		"malformed": "not-a-key",
		"unknown":   "fuse_000000000000_secret",
		"tampered":  tampered,
		"expired":   expiredPlaintext,
	} {
		_, authErr := svc.Authenticate(value)
		assert.ErrorIs(t, authErr, services.ErrInvalidAPIKey, name)
	}

	require.NoError(t, svc.Revoke(created.ID))
	_, err = svc.Authenticate(plaintext)
	assert.ErrorIs(t, err, services.ErrInvalidAPIKey, "revoked")
}

func TestAPIKeyService_RotationKeepsTheOldKeyUntilRevoked(t *testing.T) {
	// Arrange
	svc, _ := newAPIKeyService("")
	oldKey, old, err := svc.Create("prod", []auth.Scope{auth.ScopeWrite}, nil)
	require.NoError(t, err)

	// Act: issue the new key first, then revoke the old one.
	newKey, _, err := svc.Create("prod-2", []auth.Scope{auth.ScopeWrite}, nil)
	require.NoError(t, err)
	_, oldErrBefore := svc.Authenticate(oldKey)
	require.NoError(t, svc.Revoke(old.ID))
	_, oldErrAfter := svc.Authenticate(oldKey)
	_, newErr := svc.Authenticate(newKey)

	// Assert
	assert.NoError(t, oldErrBefore)
	assert.ErrorIs(t, oldErrAfter, services.ErrInvalidAPIKey)
	assert.NoError(t, newErr)
}

func TestAPIKeyService_AdminKeyFromConfig(t *testing.T) {
	adminKey := strings.Repeat("a", config.MinAdminKeyLength)
	svc, _ := newAPIKeyService(adminKey)

	key, err := svc.Authenticate(adminKey)

	require.NoError(t, err)
	assert.Equal(t, services.AdminKeyID, key.ID)
	assert.True(t, key.Allows(auth.ScopeAdmin))
}

func TestAPIKeyService_CreateRequiresName(t *testing.T) {
	svc, _ := newAPIKeyService("")
	_, _, err := svc.Create("  ", nil, nil)
	assert.Error(t, err)
}

func TestAPIKeyService_AWorkerKeyNeedsPackages(t *testing.T) {
	svc := services.NewAPIKeyService(repositories.NewMemoryAPIKeyRepository(), &config.Config{})

	_, _, err := svc.Create("erp", []auth.Scope{auth.ScopeWorker}, nil)
	require.ErrorIs(t, err, auth.ErrWorkerPackages)
	_, _, err = svc.Create("erp", []auth.Scope{auth.ScopeWrite}, nil, "acme/erp")
	require.ErrorIs(t, err, auth.ErrWorkerPackages)

	plaintext, _, err := svc.Create("erp", []auth.Scope{auth.ScopeWorker}, nil, "acme/erp")
	require.NoError(t, err)
	key, err := svc.Authenticate(plaintext)
	require.NoError(t, err)
	assert.True(t, key.WorksFor("acme/erp"))
	assert.False(t, key.WorksFor("acme/crm"))
}
