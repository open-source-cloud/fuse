package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/app/di"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/logging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/spf13/cobra"
	"go.uber.org/fx"
)

var (
	apiKeyScopesFlag    string
	apiKeyPackagesFlag  []string
	apiKeyExpiresInFlag time.Duration
)

// errAPIKeysNeedDatabase is returned when the CLI runs with the memory driver: the server's
// in-memory keys live in its own process, so keys created here would never reach it.
var errAPIKeysNeedDatabase = errors.New("api-keys commands need DB_DRIVER=postgres or mysql; with the memory driver, set API_AUTH_ADMIN_KEY and use the /v1/api-keys endpoints")

func newAPIKeysCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api-keys",
		Short: "Manage API keys for the HTTP API",
		Long: "Create, list and revoke API keys (ADR-0034). Keys are stored hashed in the database (PostgreSQL or MySQL); " +
			"the plaintext is printed once on creation. Requests authenticate with " +
			"Authorization: Bearer <key> when API_AUTH_ENABLED=true.",
	}
	cmd.AddCommand(newAPIKeysCreateCommand(), newAPIKeysListCommand(), newAPIKeysRevokeCommand())
	return cmd
}

func newAPIKeysCreateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create an API key and print it once",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			scopes, err := auth.ParseScopes(splitScopes(apiKeyScopesFlag))
			if err != nil {
				return err
			}
			var expiresAt *time.Time
			if apiKeyExpiresInFlag > 0 {
				at := time.Now().UTC().Add(apiKeyExpiresInFlag)
				expiresAt = &at
			}
			return runAPIKeysApp(func(svc services.APIKeyService) error {
				plaintext, key, createErr := svc.Create(args[0], scopes, expiresAt, apiKeyPackagesFlag...)
				if createErr != nil {
					return createErr
				}
				fmt.Printf("id:     %s\nname:   %s\nscopes: %s\n", key.ID, key.Name, joinScopes(key.Scopes))
				if len(key.Packages) > 0 {
					fmt.Printf("packages: %s\n", strings.Join(key.Packages, ","))
				}
				fmt.Printf("key:    %s\n\nStore the key now: it cannot be shown again.\n", plaintext)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&apiKeyScopesFlag, "scopes", "read", "Comma-separated scopes: read, write, admin, worker")
	cmd.Flags().StringSliceVar(&apiKeyPackagesFlag, "packages", nil, "Comma-separated packages a worker key takes steps of (needed with --scopes worker)")
	cmd.Flags().DurationVar(&apiKeyExpiresInFlag, "expires-in", 0, "Expire the key after this duration (e.g. 720h); 0 never expires")
	return cmd
}

func newAPIKeysListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List API keys (never their secrets)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return runAPIKeysApp(func(svc services.APIKeyService) error {
				keys, err := svc.List()
				if err != nil {
					return err
				}
				if len(keys) == 0 {
					fmt.Println("(no api keys)")
					return nil
				}
				now := time.Now()
				for _, k := range keys {
					status := "active"
					if !k.Active(now) {
						status = "inactive"
					}
					lastUsed := "never"
					if k.LastUsedAt != nil {
						lastUsed = k.LastUsedAt.Format(time.RFC3339)
					}
					access := "scopes=" + joinScopes(k.Scopes)
					if len(k.Packages) > 0 {
						access += " packages=" + strings.Join(k.Packages, ",")
					}
					fmt.Printf("  - %s %q %s %s last_used=%s\n", k.ID, k.Name, access, status, lastUsed)
				}
				return nil
			})
		},
	}
}

func newAPIKeysRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <id>",
		Short: "Revoke an API key",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return runAPIKeysApp(func(svc services.APIKeyService) error {
				if err := svc.Revoke(args[0]); err != nil {
					return err
				}
				fmt.Printf("revoked %s\n", args[0])
				return nil
			})
		},
	}
}

type apiKeysAppParams struct {
	fx.In
	LC    fx.Lifecycle
	Cfg   *config.Config
	Pool  *pgxpool.Pool `optional:"true"`
	MySQL *sql.DB       `optional:"true"`
	SD    fx.Shutdowner
}

// runAPIKeysApp boots config and the database, runs the action against it, and exits.
func runAPIKeysApp(action func(services.APIKeyService) error) error {
	var actionErr error
	app := fx.New(
		di.CommonModule,
		di.DatabaseModule,
		fx.Invoke(func(p apiKeysAppParams) {
			p.LC.Append(fx.Hook{
				OnStart: func(_ context.Context) error {
					if repo := apiKeyRepoFor(p.Cfg, p.Pool, p.MySQL); repo == nil {
						actionErr = errAPIKeysNeedDatabase
					} else {
						actionErr = action(services.NewAPIKeyService(repo, nil))
					}
					go func() { _ = p.SD.Shutdown() }()
					return nil
				},
			})
		}),
		fx.WithLogger(logging.NewFxLogger()),
	)
	app.Run()
	if err := app.Err(); err != nil {
		return err
	}
	return actionErr
}

// apiKeyRepoFor returns the API key repository for the database driver, or nil for the memory driver.
func apiKeyRepoFor(cfg *config.Config, pool *pgxpool.Pool, mysqlDB *sql.DB) repositories.APIKeyRepository {
	if cfg.Database.Driver == config.DBDriverPostgres && pool != nil {
		return postgres.NewAPIKeyRepository(pool)
	}
	if cfg.Database.Driver == config.DBDriverMySQL && mysqlDB != nil {
		return mysql.NewAPIKeyRepository(mysqlDB)
	}
	return nil
}

func splitScopes(csv string) []string {
	if strings.TrimSpace(csv) == "" {
		return nil
	}
	return strings.Split(csv, ",")
}

func joinScopes(scopes []auth.Scope) string {
	names := make([]string, len(scopes))
	for i, s := range scopes {
		names[i] = string(s)
	}
	return strings.Join(names, ",")
}
