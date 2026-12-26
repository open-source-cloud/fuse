package di

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/secretstore"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/rs/zerolog/log"
	"go.uber.org/fx"
)

// SecretsModule provides the SecretStore (selected by SECRETS_DRIVER). The workflow engine
// builds a per-workflow, environment-scoped Resolver from this store at execution time
// (ADR-0031), so no process-wide Resolver is provided here.
var SecretsModule = fx.Module(
	"secrets",
	fx.Provide(
		provideSecretStore,
	),
)

type secretStoreParams struct {
	fx.In
	LC     fx.Lifecycle
	Config *config.Config
	Pool   *pgxpool.Pool `optional:"true"`
	MySQL  *sql.DB       `optional:"true"`
}

// provideSecretStore selects the secret backend by SECRETS_DRIVER, mirroring the
// object-store driver pattern. Postgres and MySQL encrypt at rest (AES-256-GCM); they
// fall back to memory (with a warning) if no DB pool is available. The external
// managers are read-only. FUSE_SECRET_* values keep working for the names that the
// chosen backend does not have, so secrets can move one by one.
func provideSecretStore(p secretStoreParams) (secrets.SecretStore, error) {
	switch p.Config.Secrets.Driver {
	case "postgres":
		if p.Pool == nil {
			log.Warn().Msg("SECRETS_DRIVER=postgres but no database pool; falling back to the memory secret store")
			return secrets.NewMemorySecretStoreFromEnv(p.Config.Environment), nil
		}
		cipher, err := secrets.NewCipherFromBase64Key(p.Config.Secrets.EncryptionKey)
		if err != nil {
			return nil, fmt.Errorf("%w (set SECRETS_ENCRYPTION_KEY to a base64-encoded 32-byte key)", err)
		}
		log.Info().Str("environment", p.Config.Environment).Msg("using postgres (encrypted) secret store")
		return withEnvFallback(postgres.NewSecretStore(p.Pool, cipher), p.Config.Environment), nil
	case "mysql":
		if p.MySQL == nil {
			log.Warn().Msg("SECRETS_DRIVER=mysql but no database pool; falling back to the memory secret store")
			return secrets.NewMemorySecretStoreFromEnv(p.Config.Environment), nil
		}
		cipher, err := secrets.NewCipherFromBase64Key(p.Config.Secrets.EncryptionKey)
		if err != nil {
			return nil, fmt.Errorf("%w (set SECRETS_ENCRYPTION_KEY to a base64-encoded 32-byte key)", err)
		}
		log.Info().Str("environment", p.Config.Environment).Msg("using mysql (encrypted) secret store")
		return withEnvFallback(mysql.NewSecretStore(p.MySQL, cipher), p.Config.Environment), nil
	case "vault", "infisical", "aws-secrets-manager", "aws-parameter-store", "gcp-secret-manager", "azure-key-vault":
		ctx, cancel := context.WithCancel(context.Background())
		p.LC.Append(fx.StopHook(cancel))
		store, err := openExternalSecretStore(ctx, p.Config.Secrets)
		if err != nil {
			cancel()
			return nil, err
		}
		log.Info().Str("environment", p.Config.Environment).Str("driver", p.Config.Secrets.Driver).
			Msg("using external (read-only) secret store")
		store = secretstore.WithFallback(store, secrets.NewMemorySecretStoreFromEnv(p.Config.Environment))
		return secretstore.WithCache(store, p.Config.Secrets.CacheTTL), nil
	default:
		log.Debug().Str("environment", p.Config.Environment).Msg("using memory secret store")
		return secrets.NewMemorySecretStoreFromEnv(p.Config.Environment), nil
	}
}

func withEnvFallback(store secrets.ManagedSecretStore, environment string) secrets.SecretStore {
	return secretstore.WithManagedFallback(store, secrets.NewMemorySecretStoreFromEnv(environment))
}

// openExternalSecretStore creates the store of an external manager. ctx ends its background work.
func openExternalSecretStore(ctx context.Context, cfg config.SecretsConfig) (secrets.SecretStore, error) {
	switch cfg.Driver {
	case "vault":
		return secretstore.NewVault(secretstore.VaultConfig{
			Mount: cfg.Vault.Mount, Prefix: cfg.Prefix, RoleID: cfg.Vault.RoleID, SecretID: cfg.Vault.SecretID,
			KubernetesRole: cfg.Vault.KubernetesRole,
		})
	case "infisical":
		return secretstore.NewInfisical(ctx, secretstore.InfisicalConfig(cfg.Infisical))
	case "aws-secrets-manager":
		return secretstore.NewAWSSecretsManager(ctx, cfg.Prefix)
	case "aws-parameter-store":
		return secretstore.NewAWSParameterStore(ctx, cfg.Prefix)
	case "gcp-secret-manager":
		return secretstore.NewGCPSecretManager(ctx, cfg.GCPProject, cfg.Prefix)
	case "azure-key-vault":
		return secretstore.NewAzureKeyVault(cfg.AzureVaultURL, cfg.Prefix)
	default:
		return nil, fmt.Errorf("unknown secret manager %q", cfg.Driver)
	}
}
