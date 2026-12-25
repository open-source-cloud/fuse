// Package mysql implements the repository interfaces backed by MySQL 8 and a pluggable
// ObjectStore for data payloads. It mirrors the postgres package table for table; see
// migrations/000001_create_tables.up.sql for how PostgreSQL types map to MySQL.
package mysql

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/golang-migrate/migrate/v4"
	migratemysql "github.com/golang-migrate/migrate/v4/database/mysql"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// PoolOptions tunes the database/sql connection pool.
type PoolOptions struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// ParseDSN accepts either a go-sql-driver DSN (user:pass@tcp(host:3306)/db) or a URL
// (mysql://user:pass@host:3306/db, the form managed platforms put in DATABASE_URL) and
// returns a driver config with the settings the repositories rely on:
//   - parseTime, so DATETIME columns scan into time.Time
//   - UTC on both sides, so NOW(6) and Go timestamps agree
//   - clientFoundRows, so RowsAffected counts matched rows like PostgreSQL does
//   - READ COMMITTED isolation, PostgreSQL's default. MySQL's REPEATABLE READ takes gap locks
//     that deadlock the concurrent delete-then-insert writes done at startup.
func ParseDSN(dsn string) (*driver.Config, error) {
	if dsn == "" {
		return nil, errors.New("mysql: empty DSN")
	}

	var (
		cfg *driver.Config
		err error
	)
	if rest, ok := cutURLScheme(dsn); ok {
		cfg, err = configFromURL(rest)
	} else {
		cfg, err = driver.ParseDSN(dsn)
	}
	if err != nil {
		return nil, fmt.Errorf("mysql: parse DSN: %w", err)
	}

	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.ClientFoundRows = true
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["time_zone"] = "'+00:00'"
	cfg.Params["transaction_isolation"] = "'READ-COMMITTED'"
	return cfg, nil
}

func cutURLScheme(dsn string) (string, bool) {
	for _, scheme := range []string{"mysql://", "mariadb://"} {
		if rest, ok := strings.CutPrefix(dsn, scheme); ok {
			return rest, true
		}
	}
	return "", false
}

// configFromURL converts user:pass@host:port/db?params into a driver config.
func configFromURL(rest string) (*driver.Config, error) {
	u, err := url.Parse("mysql://" + rest)
	if err != nil {
		return nil, err
	}

	cfg := driver.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = u.Host
	if u.Port() == "" {
		cfg.Addr = u.Host + ":3306"
	}
	cfg.DBName = strings.TrimPrefix(u.Path, "/")
	if u.User != nil {
		cfg.User = u.User.Username()
		cfg.Passwd, _ = u.User.Password()
	}

	for key, values := range u.Query() {
		if len(values) == 0 {
			continue
		}
		value := values[len(values)-1]
		switch key {
		case "tls", "ssl-mode", "sslmode":
			cfg.TLSConfig = tlsConfigName(value)
		default:
			if cfg.Params == nil {
				cfg.Params = map[string]string{}
			}
			cfg.Params[key] = value
		}
	}
	return cfg, nil
}

// tlsConfigName maps common URL TLS options onto the driver's registered TLS configs.
func tlsConfigName(value string) string {
	switch strings.ToLower(value) {
	case "", "false", "disable", "disabled":
		return "false"
	case "skip-verify", "preferred", "prefer":
		return "preferred"
	default:
		return "true"
	}
}

// Open parses the DSN, opens a connection pool, and verifies it with a ping.
func Open(ctx context.Context, dsn string, opts PoolOptions) (*sql.DB, error) {
	cfg, err := ParseDSN(dsn)
	if err != nil {
		return nil, err
	}

	connector, err := driver.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("mysql: create connector: %w", err)
	}

	db := sql.OpenDB(connector)
	if opts.MaxOpenConns > 0 {
		db.SetMaxOpenConns(opts.MaxOpenConns)
	}
	if opts.MaxIdleConns > 0 {
		db.SetMaxIdleConns(opts.MaxIdleConns)
	}
	if opts.ConnMaxLifetime > 0 {
		db.SetConnMaxLifetime(opts.ConnMaxLifetime)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("mysql: ping: %w", err)
	}
	return db, nil
}

// RunMigrations applies all pending embedded migrations. It opens its own connection with
// multiStatements enabled, which the migration files need and the application pool must not have.
// A database that a newer version migrated is left as it is.
func RunMigrations(dsn string) error {
	cfg, err := ParseDSN(dsn)
	if err != nil {
		return err
	}
	cfg.MultiStatements = true

	connector, err := driver.NewConnector(cfg)
	if err != nil {
		return fmt.Errorf("mysql: create migration connector: %w", err)
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()

	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("mysql: open embedded migrations: %w", err)
	}

	target, err := migratemysql.WithInstance(db, &migratemysql.Config{DatabaseName: cfg.DBName})
	if err != nil {
		return fmt.Errorf("mysql: create migration target: %w", err)
	}

	m, err := migrate.NewWithInstance("iofs", source, "mysql", target)
	if err != nil {
		return fmt.Errorf("mysql: create migrator: %w", err)
	}

	newerVersion, newer, err := repositories.NewerDatabase(m, source)
	if err != nil {
		return fmt.Errorf("mysql: %w", err)
	}
	if newer {
		// This is an older replica in a rolling update, or a way back to the version before.
		log.Warn().Uint("version", newerVersion).Msg("a newer version of Fuse migrated the database; starting without migrations")
		return nil
	}

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("mysql: run migrations: %w", err)
	}

	version, dirty, _ := m.Version()
	log.Info().Uint("version", version).Bool("dirty", dirty).Msg("database migrations applied")
	return nil
}

// nullIfEmpty returns nil for empty strings, for nullable VARCHAR columns.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// inPlaceholders returns "?, ?, ?" for n arguments.
func inPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// maxTxAttempts bounds how often withTx retries a transaction MySQL rolled back.
const maxTxAttempts = 3

// withTx runs fn in a transaction and commits it. InnoDB may pick the transaction as a deadlock
// victim (error 1213) or time out a lock wait (1205) and roll it back; both are safe to retry, so
// fn runs again, up to maxTxAttempts times. fn must only touch the database through tx.
func withTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	var err error
	for attempt := 1; attempt <= maxTxAttempts; attempt++ {
		err = runTx(ctx, db, fn)
		if err == nil || !isRetryable(err) {
			return err
		}
		time.Sleep(time.Duration(attempt) * 10 * time.Millisecond)
	}
	return err
}

func runTx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mysql: begin tx: %w", err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// isRetryable reports whether err is an InnoDB deadlock or lock wait timeout.
func isRetryable(err error) bool {
	var mysqlErr *driver.MySQLError
	return errors.As(err, &mysqlErr) && (mysqlErr.Number == 1213 || mysqlErr.Number == 1205)
}

// queryer is satisfied by *sql.DB and *sql.Tx.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}
