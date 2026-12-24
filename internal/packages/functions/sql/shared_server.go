package sql

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// ErrSharedServerAccess is returned when the user of an allowed database can also reach the
// engine's database on the same server.
var ErrSharedServerAccess = errors.New("this database user can also see the FUSE engine's own database: use a user with rights on its own database only")

var (
	allowedMu        sync.RWMutex
	allowedDatabases map[string]struct{}
)

// AllowDatabases names the MySQL databases that workflows may use on the engine's own server.
// Every connection to one of them is checked by isolatedConnector.
func AllowDatabases(names ...string) {
	allowed := map[string]struct{}{}
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			allowed[name] = struct{}{}
		}
	}
	allowedMu.Lock()
	allowedDatabases = allowed
	allowedMu.Unlock()
}

// sharesServer reports whether the dsn is for an allowed database on the engine's MySQL server.
func sharesServer(driverName, dsn string) bool {
	if driverName != DriverMySQL {
		return false
	}
	internalMu.RLock()
	blocked := internalTargets
	internalMu.RUnlock()
	targets := parseTargets(driverName, dsn)
	if len(targets) == 0 || !onInternalServer(targets, blocked) {
		return false
	}
	allowedMu.RLock()
	defer allowedMu.RUnlock()
	for _, t := range targets {
		if _, ok := allowedDatabases[t.database]; !ok {
			return false
		}
		for _, b := range blocked {
			if strings.EqualFold(t.database, b.database) {
				return false
			}
		}
	}
	return true
}

// protectedSchemas lists the databases a workflow's user must not see: the engine's, and the
// system one that holds the grants.
func protectedSchemas() []string {
	internalMu.RLock()
	defer internalMu.RUnlock()
	names := []string{"mysql"}
	for _, t := range internalTargets {
		if t.database != "" {
			names = append(names, t.database)
		}
	}
	return names
}

// isolatedConnector refuses a connection whose user has any right on a protected database. MySQL
// lists in information_schema.schemata only the databases the user has some right on.
type isolatedConnector struct {
	driver.Connector
}

// Connect opens a connection and checks what its user can see.
func (c isolatedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := checkIsolated(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func checkIsolated(ctx context.Context, conn driver.Conn) error {
	names := protectedSchemas()
	args := make([]driver.NamedValue, len(names))
	for i, name := range names {
		args[i] = driver.NamedValue{Ordinal: i + 1, Value: strings.ToLower(name)}
	}
	query := "SELECT schema_name FROM information_schema.schemata WHERE LOWER(schema_name) IN (?" +
		strings.Repeat(", ?", len(names)-1) + ")"

	preparer, ok := conn.(driver.ConnPrepareContext)
	if !ok {
		return errors.New("check database user: driver cannot prepare statements")
	}
	stmt, err := preparer.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("check database user: %w", err)
	}
	defer func() { _ = stmt.Close() }()
	queryer, ok := stmt.(driver.StmtQueryContext)
	if !ok {
		return errors.New("check database user: driver cannot run queries")
	}
	rows, err := queryer.QueryContext(ctx, args)
	if err != nil {
		return fmt.Errorf("check database user: %w", err)
	}
	defer func() { _ = rows.Close() }()

	switch err := rows.Next(make([]driver.Value, len(rows.Columns()))); {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return fmt.Errorf("check database user: %w", err)
	default:
		return ErrSharedServerAccess
	}
}
