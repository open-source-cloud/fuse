package sql

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func shareServer(t *testing.T, engineDSN string, allowed ...string) {
	t.Helper()
	BlockInternalDatabases(engineDSN)
	AllowDatabases(allowed...)
	t.Cleanup(func() {
		BlockInternalDatabases()
		AllowDatabases()
	})
}

func TestCheckNotInternal_AllowedDatabases(t *testing.T) {
	shareServer(t, "fuse:pw@tcp(db.internal:3306)/fuse", "crm", " reports ", "fuse", "")

	tests := []struct {
		name    string
		driver  string
		dsn     string
		blocked bool
	}{
		{"allowed database", "mysql", "crm:x@tcp(db.internal:3306)/crm", false},
		{"allowed database, name with spaces in the list", "mysql", "crm:x@tcp(db.internal:3306)/reports", false},
		{"database not in the list", "mysql", "crm:x@tcp(db.internal:3306)/other", true},
		{"no database", "mysql", "crm:x@tcp(db.internal:3306)/", true},
		{"engine database, even when listed", "mysql", "crm:x@tcp(db.internal:3306)/fuse", true},
		{"allowed database with the engine's user", "mysql", "fuse:pw@tcp(db.internal:3306)/crm", true},
		{"postgres on the same address", "pgx", "postgres://crm:x@db.internal:3306/crm", true},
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

// fakeConn answers the check with the databases its user sees.
type fakeConn struct {
	driver.Conn
	visible []string
	err     error
	args    []driver.NamedValue
	closed  bool
}

func (c *fakeConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *fakeConn) Driver() driver.Driver                        { return nil }
func (c *fakeConn) Close() error                                 { c.closed = true; return nil }
func (c *fakeConn) PrepareContext(context.Context, string) (driver.Stmt, error) {
	return fakeStmt{conn: c}, nil
}

type fakeStmt struct {
	driver.Stmt
	conn *fakeConn
}

func (s fakeStmt) Close() error { return nil }
func (s fakeStmt) QueryContext(_ context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.conn.args = args
	return &fakeRows{left: s.conn.visible}, s.conn.err
}

type fakeRows struct{ left []string }

func (r *fakeRows) Columns() []string { return []string{"schema_name"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if len(r.left) == 0 {
		return io.EOF
	}
	dest[0], r.left = r.left[0], r.left[1:]
	return nil
}

func TestIsolatedConnector_Connect(t *testing.T) {
	shareServer(t, "fuse:pw@tcp(db.internal:3306)/Fuse", "crm")
	lost := errors.New("connection lost")

	tests := []struct {
		name string
		conn *fakeConn
		want error
	}{
		{"user sees only its own database", &fakeConn{}, nil},
		{"user sees the engine's database", &fakeConn{visible: []string{"fuse"}}, ErrSharedServerAccess},
		{"check fails", &fakeConn{err: lost}, lost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := isolatedConnector{tt.conn}.Connect(context.Background())

			assert.ErrorIs(t, err, tt.want)
			assert.Equal(t, tt.want != nil, tt.conn.closed)
			require.Len(t, tt.conn.args, 2)
			assert.Equal(t, "mysql", tt.conn.args[0].Value)
			assert.Equal(t, "fuse", tt.conn.args[1].Value)
		})
	}
}

// TestPools_AllowedDatabaseOnARealServer needs an administrator's DSN with a database in it, which
// stands for the engine's.
func TestPools_AllowedDatabaseOnARealServer(t *testing.T) {
	adminDSN := os.Getenv("FUSE_TEST_MYSQL_DSN")
	if adminDSN == "" {
		t.Skip("FUSE_TEST_MYSQL_DSN is not set")
	}
	cfg, err := mysql.ParseDSN(adminDSN)
	require.NoError(t, err)
	admin, err := NewPools().get(DriverMySQL, adminDSN)
	require.NoError(t, err)
	run := func(query string) {
		_, err := admin.ExecContext(context.Background(), query)
		require.NoError(t, err)
	}
	_, err = admin.ExecContext(context.Background(), "CREATE DATABASE fuse_shared_test")
	var denied *mysql.MySQLError
	if errors.As(err, &denied) && denied.Number == 1044 {
		t.Skip("the user of FUSE_TEST_MYSQL_DSN cannot create databases")
	}
	require.NoError(t, err)
	t.Cleanup(func() {
		run("DROP DATABASE fuse_shared_test")
		run("DROP USER IF EXISTS fuse_shared_test")
	})
	run("CREATE USER fuse_shared_test IDENTIFIED BY 'Shared-test-1'")
	run("GRANT SELECT ON fuse_shared_test.* TO fuse_shared_test")
	shareServer(t, adminDSN, "fuse_shared_test")
	user := *cfg
	user.User, user.Passwd, user.DBName = "fuse_shared_test", "Shared-test-1", "fuse_shared_test"
	ping := func() error {
		pools := NewPools()
		defer func() { _ = pools.Close() }()
		db, err := pools.get(DriverMySQL, user.FormatDSN())
		require.NoError(t, err)
		return db.PingContext(context.Background())
	}

	assert.NoError(t, ping())

	run("GRANT SELECT ON `" + cfg.DBName + "`.* TO fuse_shared_test")
	assert.ErrorIs(t, ping(), ErrSharedServerAccess)
}
