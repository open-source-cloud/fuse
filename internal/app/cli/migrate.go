package cli

import (
	"fmt"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func newMigrateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "migrate",
		Short: "Apply database schema migrations",
		Long: "Applies all pending embedded SQL migrations (golang-migrate) for DB_DRIVER: " +
			"DB_POSTGRES_DSN for postgres (the default when DB_DRIVER is unset) or DB_MYSQL_DSN for mysql. " +
			"Does not start the HTTP server or actor runtime.",
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg := config.Instance()
			log.Info().Str("driver", cfg.Database.Driver).Msg("running database migrations")
			if err := runMigrations(cfg.Database); err != nil {
				return err
			}
			log.Info().Msg("migrations complete")
			return nil
		},
	}
}

// runMigrations applies the migrations of the configured driver. Any driver other than mysql
// migrates PostgreSQL, which keeps the command's behavior for deployments that never set DB_DRIVER.
func runMigrations(db config.DatabaseConfig) error {
	if db.Driver == config.DBDriverMySQL {
		if db.MySQLDSN == "" {
			return fmt.Errorf("DB_MYSQL_DSN must be set")
		}
		return mysql.RunMigrations(db.MySQLDSN)
	}
	if db.PostgresDSN == "" {
		return fmt.Errorf("DB_POSTGRES_DSN must be set")
	}
	return postgres.RunMigrations(db.PostgresDSN)
}
