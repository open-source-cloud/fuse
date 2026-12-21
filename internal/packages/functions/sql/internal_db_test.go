package sql

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// fakeLookup answers lookupHost from a table for the duration of a test.
func fakeLookup(t *testing.T, table map[string][]string) {
	t.Helper()
	prev := lookupHost
	lookupHost = func(_ context.Context, host string) ([]string, error) {
		if ips, ok := table[host]; ok {
			return ips, nil
		}
		return nil, errors.New("no such host")
	}
	t.Cleanup(func() { lookupHost = prev })
}

func TestCheckNotInternal_UnspecifiedAndReusedCredentials(t *testing.T) {
	fakeLookup(t, map[string][]string{"db.internal": {"10.0.0.5"}})
	BlockInternalDatabases("postgres://fuse:s3cret@localhost:5433/fuse", "fuse:mypass@tcp(db.internal:3306)/fuse")
	t.Cleanup(func() { BlockInternalDatabases() })

	tests := []struct {
		name    string
		driver  string
		dsn     string
		blocked bool
	}{
		{"0.0.0.0 reaches localhost", "pgx", "postgres://u:x@0.0.0.0:5433/x", true},
		{":: reaches localhost", "pgx", "postgres://u:x@[::]:5433/x", true},
		{"mapped ipv4 loopback", "pgx", "postgres://u:x@[::ffff:127.0.0.1]:5433/x", true},
		{"engine postgres password on another host", "pgx", "postgres://fuse:s3cret@erp.customer.com:5432/erp", true},
		{"engine mysql password on another host", "mysql", "fuse:mypass@tcp(crm.customer.com:3306)/crm", true},
		{"same user, other password", "pgx", "postgres://fuse:other@erp.customer.com:5432/erp", false},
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

func TestCheckNotInternal_PasswordlessUserIsNotACredentialMatch(t *testing.T) {
	BlockInternalDatabases("postgres://postgres@localhost:5432/fuse")
	t.Cleanup(func() { BlockInternalDatabases() })

	assert.NoError(t, checkNotInternal("pgx", "postgres://postgres@erp.customer.com:5432/erp"))
}

func TestGuardedDialer_RefusesNamesThatResolveToTheInternalDatabase(t *testing.T) {
	fakeLookup(t, map[string][]string{
		"db.internal":             {"10.0.0.5"},
		"ep-fuse.neon.tech":       {"3.3.3.3"},
		"points-at-internal.evil": {"10.0.0.5"},
		"points-at-loopback.evil": {"127.0.0.1"},
	})
	tests := []struct {
		name     string
		internal string
		addr     string
	}{
		{"name resolving to the private internal address", "postgres://fuse:p@db.internal:5432/fuse", "points-at-internal.evil:5432"},
		{"private internal address", "postgres://fuse:p@db.internal:5432/fuse", "10.0.0.5:5432"},
		{"name resolving to loopback for a localhost database", "postgres://fuse:p@localhost:5432/fuse", "points-at-loopback.evil:5432"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			BlockInternalDatabases(tt.internal)
			t.Cleanup(func() { BlockInternalDatabases() })

			conn, err := guardedDialer(time.Second)(context.Background(), "tcp", tt.addr)

			assert.Nil(t, conn)
			assert.ErrorIs(t, err, ErrInternalDatabase)
		})
	}
}

func TestGuardedDialer_PublicAddressesAreMatchedByNameOnly(t *testing.T) {
	// a Neon engine database shares its proxy address with other customers
	fakeLookup(t, map[string][]string{"ep-fuse.neon.tech": {"3.3.3.3"}})
	BlockInternalDatabases("postgres://fuse:p@ep-fuse.neon.tech/fuse")
	t.Cleanup(func() { BlockInternalDatabases() })

	assert.False(t, blockedAddr(netip.MustParseAddr("3.3.3.3"), 5432))
}

func TestGuardedDialer_ConnectsToOtherDatabases(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	fakeLookup(t, map[string][]string{"customer-on-this-host.test": {"127.0.0.1"}})
	// the engine database is on loopback too, on another port
	BlockInternalDatabases("postgres://fuse:p@localhost:1/fuse")
	t.Cleanup(func() { BlockInternalDatabases() })

	conn, err := guardedDialer(time.Second)(context.Background(), "tcp", net.JoinHostPort("customer-on-this-host.test", port))

	require.NoError(t, err)
	_ = conn.Close()
}
