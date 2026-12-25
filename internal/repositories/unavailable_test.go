package repositories

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func TestUnavailable(t *testing.T) {
	tests := []struct {
		name                 string
		err                  error
		unavailable, refused bool
	}{
		{name: "no error"},
		{name: "a mistake of the engine", err: errors.New("cannot encode")},
		{name: "not found", err: ErrWorkflowNotFound},
		{name: "lost connection", err: driver.ErrBadConn, unavailable: true},
		{name: "no connection", err: &net.OpError{Op: "dial", Err: errors.New("refused")}, unavailable: true},
		{name: "connection closed", err: io.ErrUnexpectedEOF, unavailable: true},
		{name: "no answer in time", err: context.DeadlineExceeded, unavailable: true},
		{name: "said by a repository", err: ErrUnavailable, unavailable: true},
		{name: "mysql: read-only during a failover", err: &mysql.MySQLError{Number: 1290}, unavailable: true},
		{name: "mysql: too many connections", err: &mysql.MySQLError{Number: 1040}, unavailable: true},
		{name: "mysql: too long", err: &mysql.MySQLError{Number: 1406}, refused: true},
		{name: "postgres: shutting down", err: &pgconn.PgError{Code: "57P01"}, unavailable: true},
		{name: "postgres: disk full", err: &pgconn.PgError{Code: "53100"}, unavailable: true},
		{name: "postgres: a constraint", err: &pgconn.PgError{Code: "23503"}, refused: true},
		{name: "refused, by a repository that calls it unavailable", err: errors.Join(ErrUnavailable, &pgconn.PgError{Code: "22001"}), refused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.err
			if err != nil {
				err = fmt.Errorf("append: %w", err)
			}

			assert.Equal(t, tt.unavailable, Unavailable(err))
			assert.Equal(t, tt.refused, RefusedForItsData(err))
		})
	}
}
