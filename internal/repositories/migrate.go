package repositories

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source"
	"github.com/rs/zerolog/log"
)

// Migrate applies the migrations of files that the database does not have yet.
//
// A newer version may have migrated the database already, when a replica of this one restarts during an
// update or after going back. That is no reason not to start, because a release does not remove what the
// one before it uses (Database Migrations in docs/CONTRIBUTE.md), so the database is left as it is.
func Migrate(m *migrate.Migrate, files source.Driver) error {
	newest, err := newestMigration(files)
	if err != nil {
		return fmt.Errorf("read the migrations: %w", err)
	}
	version, dirty, err := m.Version()
	if err != nil && !errors.Is(err, migrate.ErrNilVersion) {
		return fmt.Errorf("read the version of the database: %w", err)
	}
	if err == nil && version > newest {
		if dirty {
			return fmt.Errorf("migration %d of a newer version did not finish", version)
		}
		log.Warn().Uint("version", version).Uint("newest_known", newest).
			Msg("a newer version migrated the database, starting without changing it")
		return nil
	}

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("run migrations: %w", err)
	}
	version, dirty, _ = m.Version()
	log.Info().Uint("version", version).Bool("dirty", dirty).Msg("database migrations applied")
	return nil
}

func newestMigration(files source.Driver) (uint, error) {
	newest, err := files.First()
	if err != nil {
		return 0, err
	}
	for {
		next, err := files.Next(newest)
		if errors.Is(err, fs.ErrNotExist) {
			return newest, nil
		}
		if err != nil {
			return 0, err
		}
		newest = next
	}
}
