package services

import (
	"errors"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
)

// Codes of the errors a query of a data table answers with, over REST and GraphQL.
const (
	// CodeInvalidQuery is for a filter, sort or page that cannot be used
	CodeInvalidQuery = "INVALID_QUERY"
	// CodeDataTableSetup is for a data table that has to be set up again
	CodeDataTableSetup = "DATA_TABLE_SETUP"
	// CodeDatabaseError is for a customer database that failed or took too long
	CodeDatabaseError = "DATABASE_ERROR"
)

// DataTableQueryError returns the code and message a caller gets for a failed query. What a customer
// database says is not among them, since it can show names the caller should not see: hidden is then
// true, and the error belongs in the log. The code is empty for an error of the engine itself.
func DataTableQueryError(err error) (code, message string, hidden bool) {
	switch {
	case errors.Is(err, sqlpkg.ErrBadQuery), errors.Is(err, sqlpkg.ErrTooManyItems):
		return CodeInvalidQuery, err.Error(), false
	case errors.Is(err, ErrDataTableSetup), errors.Is(err, datamodel.ErrTableNotFound):
		return CodeDataTableSetup, err.Error(), false
	case errors.Is(err, ErrDataTableDatabase):
		return CodeDatabaseError, "the database of this data table failed or took too long. The log of the server says why", true
	}
	return "", "", true
}
