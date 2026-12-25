package repositories

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrUnavailable means that the database or the object store did not take a write now, and may take
	// the same one later. It may have been stored or not. The journal, the trace and the state of a
	// workflow can be written again after it.
	ErrUnavailable = errors.New("the storage did not take the write")

	// ErrJournalConflict means that another instance of the workflow already wrote other entries at the
	// same place of its journal.
	ErrJournalConflict = errors.New("another instance wrote the journal of this workflow")
)

// The errors of MySQL about the data of a statement. The same data gets the same error again.
var mysqlDataErrors = map[uint16]bool{
	1048: true, // a column cannot be null
	1062: true, // duplicate key
	1136: true, // wrong number of columns
	1153: true, // the packet is too large
	1264: true, // a number is out of range
	1292: true, // a wrong date or number
	1366: true, // text that the character set does not have
	1406: true, // too long for the column
	1451: true, // a row still refers to it
	1452: true, // it refers to a row that does not exist
	3819: true, // a check constraint
}

// RefusedForItsData reports whether the database refused a statement for what is in it, so that it is of
// no use to send it again. Every other refusal can pass: the server is read-only while another one takes
// over, has no connections or disk left, or is about to stop.
func RefusedForItsData(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlDataErrors[mysqlErr.Number]
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		switch pgErr.Code[:2] {
		case "22", "23", "54": // the data, a constraint, a limit of the server
			return true
		}
	}
	return false
}

// Unavailable reports whether err says that the database or the object store does not answer, or answers
// that it cannot work now, and nothing about the request itself.
func Unavailable(err error) bool {
	if err == nil || RefusedForItsData(err) {
		return false
	}
	var (
		netErr     net.Error
		mysqlErr   *mysql.MySQLError
		pgErr      *pgconn.PgError
		connectErr *pgconn.ConnectError
	)
	return errors.Is(err, ErrUnavailable) ||
		errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &netErr) || errors.As(err, &connectErr) || errors.As(err, &mysqlErr) || errors.As(err, &pgErr)
}
