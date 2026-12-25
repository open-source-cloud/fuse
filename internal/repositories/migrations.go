package repositories

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source"
)

// NewerDatabase reports whether a later version of Fuse migrated the database of m, so that migrations
// has none for its version, and returns that version. It is false for a migration that stopped halfway,
// which Up refuses.
func NewerDatabase(m *migrate.Migrate, migrations source.Driver) (version uint, newer bool, err error) {
	version, dirty, err := m.Version()
	if errors.Is(err, migrate.ErrNilVersion) || (err == nil && dirty) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the version of the database: %w", err)
	}
	last, err := migrations.First()
	for err == nil {
		var next uint
		if next, err = migrations.Next(last); err == nil {
			last = next
		}
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return 0, false, fmt.Errorf("read the embedded migrations: %w", err)
	}
	return version, version > last, nil
}
