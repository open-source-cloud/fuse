package di

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

func TestProvideSecretStore_ExternalManagers(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("VAULT_ADDR", "http://127.0.0.1:1")
	t.Setenv("VAULT_TOKEN", "t")
	complete := config.SecretsConfig{
		Prefix: "fuse", CacheTTL: time.Second, AzureVaultURL: "https://acme.vault.azure.net",
		Infisical: config.InfisicalSecretsConfig{ProjectID: "p", ClientID: "c", ClientSecret: "s"},
	}
	for _, driver := range []string{"vault", "infisical", "aws-secrets-manager", "aws-parameter-store", "azure-key-vault"} {
		t.Run(driver, func(t *testing.T) {
			lc := fxtest.NewLifecycle(t)
			cfg := complete
			cfg.Driver = driver
			store, err := provideSecretStore(secretStoreParams{LC: lc, Config: &config.Config{Secrets: cfg}})
			require.NoError(t, err)
			_, writable := store.(secrets.ManagedSecretStore)
			assert.False(t, writable)
			lc.RequireStart().RequireStop()
		})
	}
	for driver, setting := range map[string]string{
		"infisical": "SECRETS_INFISICAL_PROJECT_ID", "gcp-secret-manager": "SECRETS_GCP_PROJECT", "azure-key-vault": "SECRETS_AZURE_VAULT_URL",
	} {
		t.Run(driver+" without settings", func(t *testing.T) {
			_, err := provideSecretStore(secretStoreParams{
				LC: fxtest.NewLifecycle(t), Config: &config.Config{Secrets: config.SecretsConfig{Driver: driver}},
			})
			require.ErrorContains(t, err, setting)
		})
	}
}

func TestWithEnvFallback(t *testing.T) {
	t.Setenv("FUSE_SECRET_FROM_ENV", "env")
	store := withEnvFallback(secrets.NewMemorySecretStore(), "default")

	value, err := store.Resolve(t.Context(), secrets.Scope{Environment: "default"}, "FROM_ENV")
	require.NoError(t, err)
	assert.Equal(t, "env", value.Reveal())
	_, err = store.Resolve(t.Context(), secrets.Scope{Environment: "staging"}, "FROM_ENV")
	require.ErrorIs(t, err, secrets.ErrSecretNotFound, "the variables belong to one environment")
	_, writable := store.(secrets.ManagedSecretStore)
	assert.True(t, writable)
}
