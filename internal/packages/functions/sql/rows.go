package sql

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/packages/files"
)

// functions are the workflow functions over the pools and the saved data models.
type functions struct {
	*Pools
	models *datamodel.Registry
	files  *files.Store
}

// model loads the data model rows are mapped to, nil when none is named.
func (p *functions) model(reference string) (*datamodel.Compiled, error) {
	if strings.TrimSpace(reference) == "" {
		return nil, nil
	}
	if p.models == nil {
		return nil, fmt.Errorf("%s: %w", reference, datamodel.ErrNotFound)
	}
	return p.models.Load(reference)
}

// mappableColumns checks that every column can be a field and returns the ones that hold a Postgres
// array, which the driver otherwise gives as text such as {a,b}.
func mappableColumns(rows *sql.Rows, names []string) (map[int]struct{}, error) {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, twice := seen[name]; twice {
			return nil, fmt.Errorf("%w: %q appears twice, give one an alias", ErrColumnNames, name)
		}
		seen[name] = struct{}{}
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	arrays := map[int]struct{}{}
	for i, t := range types {
		if strings.HasPrefix(t.DatabaseTypeName(), "_") {
			arrays[i] = struct{}{}
		}
	}
	return arrays, nil
}

// arrayColumn reads a one-dimensional Postgres array as a list of texts and nulls. The data model
// then gives each its type.
type arrayColumn struct {
	into *any
}

// Scan implements sql.Scanner.
func (a *arrayColumn) Scan(src any) error {
	*a.into = nil
	if src == nil {
		return nil
	}
	var texts []*string
	if err := pgtype.NewMap().SQLScanner(&texts).Scan(src); err != nil {
		return fmt.Errorf("read array: %w", err)
	}
	list := make([]any, len(texts))
	for i, text := range texts {
		if text != nil {
			list[i] = *text
		}
	}
	*a.into = list
	return nil
}
