package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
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

// beginner is a pool or one of its connections.
type beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// beginRead starts the read-only transaction every free query runs in. The database is told to
// stop the statement too, since closing a connection does not end what the server is running.
func beginRead(ctx context.Context, db beginner, driverName string, timeout time.Duration) (*sql.Tx, error) {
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

// queryColumns reads the columns a query would return, without reading a row. They say less than
// the catalog: no sizes, enum values or TINYINT(1).
func queryColumns(ctx context.Context, db *sql.DB, req DescribeRequest) ([]column, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if isMySQL(req.Driver) {
		return mysqlQueryColumns(ctx, conn, req)
	}
	return postgresQueryColumns(ctx, conn, req.SQL)
}

// postgresQueryColumns only prepares the query, so nothing in it runs.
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

// mysqlQueryColumns runs the query with a limit of zero rows, because the driver does not tell the
// columns of a prepared statement. The connection is then dropped, so that the limit goes with it.
func mysqlQueryColumns(ctx context.Context, conn *sql.Conn, req DescribeRequest) ([]column, error) {
	defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	tx, err := beginRead(ctx, conn, req.Driver, describeTimeout)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "SET SESSION sql_select_limit = 0"); err != nil {
		return nil, fmt.Errorf("limit the rows of the query: %w", err)
	}
	rows, err := tx.QueryContext(ctx, req.SQL, req.Args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		stop() // a query with its own LIMIT still has rows, which closing would read
		_ = rows.Close()
	}()
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	columns := make([]column, len(types))
	for i, t := range types {
		c := column{name: t.Name(), nullable: true}
		c.typ, c.unsigned = strings.CutPrefix(strings.ToLower(t.DatabaseTypeName()), "unsigned ")
		if nullable, known := t.Nullable(); known {
			c.nullable = nullable
		}
		columns[i] = c
	}
	return columns, nil
}
