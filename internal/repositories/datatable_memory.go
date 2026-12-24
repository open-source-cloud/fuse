package repositories

import (
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// MemoryDataTableRepository is the in-memory DataTableRepository.
type MemoryDataTableRepository struct {
	mu     sync.RWMutex
	tables map[string]datamodel.DataTable
}

// compile-time assertion.
var _ DataTableRepository = (*MemoryDataTableRepository)(nil)

// NewMemoryDataTableRepository creates a new in-memory DataTableRepository.
func NewMemoryDataTableRepository() *MemoryDataTableRepository {
	return &MemoryDataTableRepository{tables: map[string]datamodel.DataTable{}}
}

// Find returns a table by name.
func (r *MemoryDataTableRepository) Find(name string) (*datamodel.DataTable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found, ok := r.tables[name]
	if !ok {
		return nil, datamodel.ErrTableNotFound
	}
	return copyDataTable(found), nil
}

// List returns every table, by name.
func (r *MemoryDataTableRepository) List() ([]*datamodel.DataTable, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*datamodel.DataTable, 0, len(r.tables))
	for _, t := range r.tables {
		out = append(out, copyDataTable(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Save inserts or replaces a table.
func (r *MemoryDataTableRepository) Save(table *datamodel.DataTable) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	table.CreatedAt, table.UpdatedAt = now, now
	if old, ok := r.tables[table.Name]; ok {
		table.CreatedAt = old.CreatedAt
	}
	r.tables[table.Name] = *copyDataTable(*table)
	return nil
}

// Delete removes a table.
func (r *MemoryDataTableRepository) Delete(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tables[name]; !ok {
		return datamodel.ErrTableNotFound
	}
	delete(r.tables, name)
	return nil
}

func copyDataTable(t datamodel.DataTable) *datamodel.DataTable {
	t.Key = slices.Clone(t.Key)
	return &t
}
