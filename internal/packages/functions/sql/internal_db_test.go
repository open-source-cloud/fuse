package sql

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCheckNotInternal(t *testing.T) {
	BlockInternalDatabases(
		"postgres://fuse:pw@ep-cool-sun-123456.us-east-2.aws.neon.tech/fuse?sslmode=require",
		"fuse:pw@tcp(db.internal:3306)/fuse",
		"postgres://fuse:pw@localhost:5433/fuse",
	)
	t.Cleanup(func() { BlockInternalDatabases() })

	tests := []struct {
		name    string
		driver  string
		dsn     string
		blocked bool
	}{
		{"same neon host, other user", "pgx", "postgres://reader:x@EP-COOL-SUN-123456.us-east-2.aws.neon.tech./other", true},
		{"neon pooler of the same endpoint", "pgx", "postgres://u:x@ep-cool-sun-123456-pooler.us-east-2.aws.neon.tech/fuse", true},
		{"neon endpoint in options", "pgx", "postgres://u:x@other.us-east-2.aws.neon.tech/fuse?options=endpoint%3Dep-cool-sun-123456", true},
		{"keyword dsn", "pgx", "host=ep-cool-sun-123456.us-east-2.aws.neon.tech user=x dbname=fuse", true},
		{"fallback host", "pgx", "postgres://u:x@customer.example.com,ep-cool-sun-123456.us-east-2.aws.neon.tech/db", true},
		{"other neon endpoint", "pgx", "postgres://u:x@ep-other-777.us-east-2.aws.neon.tech/fuse", false},
		{"mysql same server", "mysql", "other:x@tcp(DB.internal:3306)/crm", true},
		{"mysql url form", "mysql", "mysql://other:x@db.internal/crm", true},
		{"mysql other port", "mysql", "other:x@tcp(db.internal:3307)/crm", false},
		{"loopback alias", "pgx", "postgres://u:x@127.0.0.1:5433/x", true},
		{"loopback other port", "pgx", "postgres://u:x@127.0.0.1:5432/x", false},
		{"customer database", "pgx", "postgres://u:x@erp.customer.com:5432/erp", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkNotInternal(tt.driver, tt.dsn)
			if tt.blocked {
				assert.ErrorIs(t, err, ErrInternalDatabase)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestPools_RefuseTheInternalDatabase(t *testing.T) {
	BlockInternalDatabases("postgres://fuse:pw@db.internal:5432/fuse")
	t.Cleanup(func() { BlockInternalDatabases() })
	p := NewPools()

	_, err := p.get("postgres", "postgres://attacker:guess@db.internal/fuse")

	assert.ErrorIs(t, err, ErrInternalDatabase)
	assert.Zero(t, p.Len())
}

func TestCheckNotInternal_NothingBlockedByDefault(t *testing.T) {
	BlockInternalDatabases()
	assert.NoError(t, checkNotInternal("pgx", "postgres://u:x@localhost/fuse"))
}
