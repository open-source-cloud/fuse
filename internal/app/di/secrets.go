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
// fall back to memory (with a warning) if no DB pool is available. Vault and Infisical are
// read-only.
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
		return postgres.NewSecretStore(p.Pool, cipher), nil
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
		return mysql.NewSecretStore(p.MySQL, cipher), nil
	case "vault":
		store, err := secretstore.NewVault(secretstore.VaultConfig{
			Mount: p.Config.Secrets.Vault.Mount, Prefix: p.Config.Secrets.Prefix,
			RoleID: p.Config.Secrets.Vault.RoleID, SecretID: p.Config.Secrets.Vault.SecretID,
			KubernetesRole: p.Config.Secrets.Vault.KubernetesRole,
		})
		if err != nil {
			return nil, err
		}
		log.Info().Str("environment", p.Config.Environment).Msg("using vault (read-only) secret store")
		return secretstore.WithCache(store, p.Config.Secrets.CacheTTL), nil
	case "infisical":
		ctx, cancel := context.WithCancel(context.Background())
		p.LC.Append(fx.StopHook(cancel))
		store, err := secretstore.NewInfisical(ctx, secretstore.InfisicalConfig(p.Config.Secrets.Infisical))
		if err != nil {
			cancel()
			return nil, err
		}
		log.Info().Str("environment", p.Config.Environment).Msg("using infisical (read-only) secret store")
		return secretstore.WithCache(store, p.Config.Secrets.CacheTTL), nil
	default:
		log.Debug().Str("environment", p.Config.Environment).Msg("using memory secret store")
		return secrets.NewMemorySecretStoreFromEnv(p.Config.Environment), nil
	}
}
