package sql

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/go-mysql-org/go-mysql/client"
	protocol "github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-sql-driver/mysql"
)

// ErrNoColumns is returned for a statement whose columns the database tells only by running it.
var ErrNoColumns = errors.New("the database does not tell the columns of this statement, use a SELECT")

// mysqlQueryColumns asks the server to prepare the query and reads the columns it answers with. The
// driver of the pools throws that answer away, hence another client. The caller has just taken a
// connection from the pool of the same dsn, which checked the server and what its user can see.
func mysqlQueryColumns(ctx context.Context, dsn, query string) ([]column, error) {
	conn, err := dialMySQL(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	prepared, err := conn.Prepare(query)
	if err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	fields, err := prepared.GetColumnFields()
	if err != nil {
		return nil, fmt.Errorf("read columns: %w", err)
	}
	if len(fields) == 0 {
		return nil, ErrNoColumns
	}
	columns := make([]column, len(fields))
	for i, field := range fields {
		columns[i] = column{
			name:     string(field.Name),
			typ:      mysqlTypes[field.Type],
			unsigned: field.Flag&protocol.UNSIGNED_FLAG != 0,
			nullable: field.Flag&protocol.NOT_NULL_FLAG == 0,
		}
	}
	return columns, nil
}

// mysqlTypes names the types that are not text in a model.
var mysqlTypes = map[uint8]string{
	protocol.MYSQL_TYPE_TINY:       "tinyint",
	protocol.MYSQL_TYPE_SHORT:      "smallint",
	protocol.MYSQL_TYPE_INT24:      "mediumint",
	protocol.MYSQL_TYPE_LONG:       "int",
	protocol.MYSQL_TYPE_LONGLONG:   "bigint",
	protocol.MYSQL_TYPE_YEAR:       "year",
	protocol.MYSQL_TYPE_FLOAT:      "float",
	protocol.MYSQL_TYPE_DOUBLE:     "double",
	protocol.MYSQL_TYPE_DECIMAL:    "decimal",
	protocol.MYSQL_TYPE_NEWDECIMAL: "decimal",
	protocol.MYSQL_TYPE_DATE:       "date",
	protocol.MYSQL_TYPE_NEWDATE:    "date",
	protocol.MYSQL_TYPE_DATETIME:   "datetime",
	protocol.MYSQL_TYPE_TIMESTAMP:  "timestamp",
	protocol.MYSQL_TYPE_JSON:       "json",
}

// dialMySQL connects with the address, user and TLS of a dsn, under the rules of openHardened.
func dialMySQL(ctx context.Context, dsn string) (*client.Conn, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		// the driver error can echo the dsn, so keep it out of the answer
		return nil, errors.New("invalid dsn")
	}
	dial := (&net.Dialer{Timeout: cfg.Timeout}).DialContext
	if guarding() && !sharesServer(DriverMySQL, dsn) {
		dial = guardedDialer(cfg.Timeout)
	}
	connect := func(options ...client.Option) (*client.Conn, error) {
		return client.ConnectWithDialer(ctx, cfg.Net, cfg.Addr, cfg.User, cfg.Passwd, cfg.DBName, bounded(dial), options...)
	}
	if cfg.TLS == nil {
		return connect()
	}
	conn, err := connect(func(c *client.Conn) error {
		c.SetTLSConfig(cfg.TLS)
		return nil
	})
	if err != nil && cfg.AllowFallbackToPlaintext {
		return connect()
	}
	return conn, err
}

// bounded gives a connection the deadline of its context, which also ends a slow sign-in.
func bounded(dial client.Dialer) client.Dialer {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if deadline, ok := ctx.Deadline(); ok {
			if err := conn.SetDeadline(deadline); err != nil {
				_ = conn.Close()
				return nil, err
			}
		}
		return conn, nil
	}
}
