package repositories_test

import (
	"testing"

	"github.com/golang-migrate/migrate/v4"
	dbstub "github.com/golang-migrate/migrate/v4/database/stub"
	"github.com/golang-migrate/migrate/v4/source"
	sourcestub "github.com/golang-migrate/migrate/v4/source/stub"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

func TestNewerDatabase(t *testing.T) {
	tests := map[string]struct {
		version int
		dirty   bool
		want    bool
	}{
		"empty":                     {version: -1},
		"older":                     {version: 1},
		"the same":                  {version: 3},
		"newer":                     {version: 4, want: true},
		"newer and stopped halfway": {version: 4, dirty: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			migrations := &sourcestub.Stub{Migrations: source.NewMigrations()}
			for _, version := range []uint{1, 3} {
				migrations.Migrations.Append(&source.Migration{Version: version, Direction: source.Up})
			}
			database := &dbstub.Stub{CurrentVersion: tt.version, IsDirty: tt.dirty}
			m, err := migrate.NewWithInstance("stub", migrations, "stub", database)
			require.NoError(t, err)

			_, newer, err := repositories.NewerDatabase(m, migrations)

			require.NoError(t, err)
			assert.Equal(t, tt.want, newer)
		})
	}
}
