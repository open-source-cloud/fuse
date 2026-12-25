package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	// describeTimeout is how long a database has to describe a table or query.
	describeTimeout = 30 * time.Second
	// serverTimeoutMargin lets the caller give up first, so the error is always the caller's.
	serverTimeoutMargin = time.Second
	// mysqlUnknownVariable is the error of a server without max_execution_time, such as MariaDB.
	mysqlUnknownVariable = 1193
)

// beginRead starts the read-only transaction every free query runs in. The database is told to
// stop the statement too, since closing a connection does not end what the server is running.
func beginRead(ctx context.Context, db *sql.DB, driverName string, timeout time.Duration) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	millis := (timeout + serverTimeoutMargin).Milliseconds()
	if isMySQL(driverName) {
		_, err = tx.ExecContext(ctx, "SET SESSION max_execution_time = ?", millis)
		var refused *mysql.MySQLError
		if errors.As(err, &refused) && refused.Number == mysqlUnknownVariable {
			err = nil
		}
	} else {
		_, err = tx.ExecContext(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(millis, 10))
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("limit the time of the query: %w", err)
	}
	return tx, nil
}

// queryColumns reads the columns a query would return. Both databases only prepare it, so nothing in
// it runs. They say less than the catalog: no sizes, enum values or TINYINT(1).
func queryColumns(ctx context.Context, db *sql.DB, req DescribeRequest) ([]column, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if isMySQL(req.Driver) {
		return mysqlQueryColumns(ctx, req.DSN, req.SQL)
	}
	return postgresQueryColumns(ctx, conn, req.SQL)
}

func postgresQueryColumns(ctx context.Context, conn *sql.Conn, query string) ([]column, error) {
	var columns []column
	err := conn.Raw(func(driverConn any) error {
		c, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return errors.New("read columns: unexpected postgres driver")
		}
		// An empty name leaves no prepared statement behind.
		described, err := c.Conn().Prepare(ctx, "", query)
		if err != nil {
			return err
		}
		columns = postgresFields(c.Conn(), described)
		return nil
	})
	return columns, err
}

func postgresFields(conn *pgx.Conn, described *pgconn.StatementDescription) []column {
	columns := make([]column, len(described.Fields))
	for i, field := range described.Fields {
		c := column{name: field.Name, nullable: true}
		if t, ok := conn.TypeMap().TypeForOID(field.DataTypeOID); ok {
			c.typ, c.array = strings.CutPrefix(strings.ToLower(t.Name), "_")
		}
		columns[i] = c
	}
	return columns
}
