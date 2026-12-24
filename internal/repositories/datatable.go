package repositories

import "github.com/open-source-cloud/fuse/internal/datamodel"

// DataTableRepository stores which tables may be queried (ADR-0087). Lookups return
// datamodel.ErrTableNotFound when there is no table with the name.
type DataTableRepository interface {
	Find(name string) (*datamodel.DataTable, error)
	// List returns every table, by name.
	List() ([]*datamodel.DataTable, error)
	// Save inserts the table or replaces the one with its name, and sets its times.
	Save(table *datamodel.DataTable) error
	Delete(name string) error
}
