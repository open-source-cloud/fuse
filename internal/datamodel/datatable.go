package datamodel

import (
	"errors"
	"time"
)

// ErrTableNotFound is returned when no data table has the name.
var ErrTableNotFound = errors.New("data table not found")

// DataTable is a table in a customer database that may be queried through the API (ADR-0087). Its
// rows are objects of a data model. Only where it is comes here, never a connection string.
type DataTable struct {
	Name string
	// DataModel is a reference: product or product@2.
	DataModel string
	Driver    string
	// Credential or Secret names the stored connection string.
	Credential  string
	Secret      string
	Environment string
	// Table is the name in the database, with its schema if needed.
	Table string
	// Key lists the fields that identify a row.
	Key       []string
	CreatedAt time.Time
	UpdatedAt time.Time
}
