package di

import (
	"context"
	"database/sql"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories/mysql"
	"github.com/open-source-cloud/fuse/internal/repositories/postgres"
	"github.com/rs/zerolog/log"
	"go.uber.org/fx"
)

// DatabaseModule provides the connection pool for the selected DB_DRIVER (PostgreSQL or
// MySQL) and, for PostgreSQL in HA mode, the LISTEN/NOTIFY listener.
var DatabaseModule = fx.Module(
	"database",
	fx.Provide(providePgxPool),
	fx.Provide(provideMySQLDB),
	fx.Provide(providePgListener),
)

// mysqlDBResult wraps the pool so fx can provide a nil *sql.DB when driver != mysql.
type mysqlDBResult struct {
	fx.Out
	DB *sql.DB `optional:"true"`
}

func provideMySQLDB(lc fx.Lifecycle, cfg *config.Config) (mysqlDBResult, error) {
	if cfg.Database.Driver != config.DBDriverMySQL {
		return mysqlDBResult{}, nil
	}

	if cfg.Database.MySQLDSN == "" {
		log.Warn().Msg("DB_DRIVER=mysql but DB_MYSQL_DSN is empty")
		return mysqlDBResult{}, nil
	}

	log.Info().Msg("connecting to MySQL...")
	db, err := mysql.Open(context.Background(), cfg.Database.MySQLDSN, mysql.PoolOptions{
		MaxOpenConns:    int(cfg.Database.MaxOpenConns),
		MaxIdleConns:    int(cfg.Database.MaxIdleConns),
		ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
	})
	if err != nil {
		return mysqlDBResult{}, err
	}

	// Run migrations eagerly so tables exist before fx.Invoke calls that register internal packages.
	log.Info().Msg("running database migrations...")
	if err := mysql.RunMigrations(cfg.Database.MySQLDSN); err != nil {
		_ = db.Close()
		return mysqlDBResult{}, err
	}

	lc.Append(fx.Hook{
		OnStop: func(_ context.Context) error {
			log.Info().Msg("closing MySQL connection pool")
			return db.Close()
		},
	})

	log.Info().Msg("MySQL pool created")
	return mysqlDBResult{DB: db}, nil
}

// pgxPoolResult wraps the pool so fx can provide a nil *pgxpool.Pool when driver=memory.
type pgxPoolResult struct {
	fx.Out
	Pool *pgxpool.Pool `optional:"true"`
}

func providePgxPool(lc fx.Lifecycle, cfg *config.Config) (pgxPoolResult, error) {
	if cfg.Database.Driver != config.DBDriverPostgres {
		log.Debug().Msg("database driver is not postgres, skipping pool creation")
		return pgxPoolResult{}, nil
	}

	if cfg.Database.PostgresDSN == "" {
		log.Warn().Msg("DB_DRIVER=postgres but DB_POSTGRES_DSN is empty")
		return pgxPoolResult{}, nil
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.Database.PostgresDSN)
	if err != nil {
		return pgxPoolResult{}, err
	}
	poolCfg.MaxConns = cfg.Database.MaxOpenConns
	// No MinConns: the pool would reopen connections every ConnMaxLifetime, which wakes a database
	// that scales to zero (ADR-0044). Used connections stay in the pool for MaxConnIdleTime.
	poolCfg.MaxConnLifetime = cfg.Database.ConnMaxLifetime

	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return pgxPoolResult{}, err
	}

	// Run migrations eagerly (during Provide phase) so tables exist before
	// fx.Invoke calls that register internal packages.
	log.Info().Msg("pinging PostgreSQL...")
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		return pgxPoolResult{}, err
	}
	log.Info().Msg("running database migrations...")
	if err := postgres.RunMigrations(cfg.Database.PostgresDSN); err != nil {
		pool.Close()
		return pgxPoolResult{}, err
	}

	lc.Append(fx.Hook{
		OnStop: func(_ context.Context) error {
			log.Info().Msg("closing PostgreSQL connection pool")
			pool.Close()
			return nil
		},
	})

	logPgxPoolCreated(poolCfg)
	return pgxPoolResult{Pool: pool}, nil
}

// logPgxPoolCreated names the database without the DSN, which carries the password.
func logPgxPoolCreated(poolCfg *pgxpool.Config) {
	log.Info().
		Str("host", poolCfg.ConnConfig.Host).
		Uint16("port", poolCfg.ConnConfig.Port).
		Str("database", poolCfg.ConnConfig.Database).
		Msg("PostgreSQL pool created")
}

// pgListenerResult wraps the PgListener so fx can provide nil when not needed.
type pgListenerResult struct {
	fx.Out
	Listener *postgres.PgListener `optional:"true"`
}

func providePgListener(cfg *config.Config) (pgListenerResult, error) {
	if cfg.Database.Driver != config.DBDriverPostgres || !cfg.HA.Enabled {
		log.Debug().Msg("PG listener not needed (driver != postgres or HA disabled)")
		return pgListenerResult{}, nil
	}

	if cfg.Database.PostgresDSN == "" {
		return pgListenerResult{}, nil
	}

	listener, err := postgres.NewPgListener(context.Background(), cfg.Database.PostgresDSN)
	if err != nil {
		return pgListenerResult{}, err
	}

	log.Info().Msg("PG LISTEN/NOTIFY listener created")
	return pgListenerResult{Listener: listener}, nil
}
