package repositories

import (
	"sort"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// MemoryDataModelRepository is the in-memory DataModelRepository.
type MemoryDataModelRepository struct {
	mu sync.RWMutex
	// models holds the versions of each model, oldest first.
	models map[string][]datamodel.Model
}

// compile-time assertion.
var _ DataModelRepository = (*MemoryDataModelRepository)(nil)

// NewMemoryDataModelRepository creates a new in-memory DataModelRepository.
func NewMemoryDataModelRepository() *MemoryDataModelRepository {
	return &MemoryDataModelRepository{models: map[string][]datamodel.Model{}}
}

// Find returns one version of a model, or the latest when version is 0.
func (r *MemoryDataModelRepository) Find(id string, version int) (*datamodel.Model, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	versions := r.models[id]
	if version == 0 {
		version = len(versions)
	}
	if version < 1 || version > len(versions) {
		return nil, datamodel.ErrNotFound
	}
	found := versions[version-1]
	return &found, nil
}

// List returns the latest version of every model, by id and without the schema.
func (r *MemoryDataModelRepository) List() ([]*datamodel.Model, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*datamodel.Model, 0, len(r.models))
	for _, versions := range r.models {
		out = append(out, withoutSchema(versions[len(versions)-1]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ListVersions returns the versions of a model, newest first and without the schema.
func (r *MemoryDataModelRepository) ListVersions(id string) ([]*datamodel.Model, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	versions := r.models[id]
	if len(versions) == 0 {
		return nil, datamodel.ErrNotFound
	}
	out := make([]*datamodel.Model, 0, len(versions))
	for i := len(versions) - 1; i >= 0; i-- {
		out = append(out, withoutSchema(versions[i]))
	}
	return out, nil
}

// Add saves the model as its next version.
func (r *MemoryDataModelRepository) Add(model *datamodel.Model) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	model.Version = len(r.models[model.ID]) + 1
	model.CreatedAt = time.Now().UTC()
	r.models[model.ID] = append(r.models[model.ID], *model)
	return nil
}

// Delete removes a model with all its versions.
func (r *MemoryDataModelRepository) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.models[id]; !ok {
		return datamodel.ErrNotFound
	}
	delete(r.models, id)
	return nil
}

func withoutSchema(m datamodel.Model) *datamodel.Model {
	m.Schema = nil
	return &m
}
