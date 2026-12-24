package repositories

import (
	"maps"
	"sync"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// MemoryPackageRepository is a memory package repository
type MemoryPackageRepository struct {
	mu       sync.RWMutex
	packages map[string]*workflow.Package
	saved    map[string]time.Time
}

// NewMemoryPackageRepository creates a new memory package repository
func NewMemoryPackageRepository() *MemoryPackageRepository {
	return &MemoryPackageRepository{
		packages: make(map[string]*workflow.Package),
		saved:    make(map[string]time.Time),
	}
}

// FindByID finds a package by ID in the memory repository
func (r *MemoryPackageRepository) FindByID(id string) (*workflow.Package, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	pkg, ok := r.packages[id]
	if !ok {
		return nil, ErrPackageNotFound
	}
	return pkg, nil
}

// FindAll finds all packages in the memory repository
func (r *MemoryPackageRepository) FindAll() ([]*workflow.Package, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	pkgs := make([]*workflow.Package, 0, len(r.packages))
	for _, pkg := range r.packages {
		pkgs = append(pkgs, pkg)
	}

	// if no packages are found, return an empty slice
	if len(pkgs) == 0 {
		return []*workflow.Package{}, nil
	}

	return pkgs, nil
}

// UpdatedAt returns when each package was last saved.
func (r *MemoryPackageRepository) UpdatedAt() (map[string]time.Time, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return maps.Clone(r.saved), nil
}

// Save saves a package to the memory repository
func (r *MemoryPackageRepository) Save(pkg *workflow.Package) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.packages[pkg.ID] = pkg
	r.saved[pkg.ID] = time.Now()
	return nil
}

// Delete deletes a package from the memory repository
func (r *MemoryPackageRepository) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.packages, id)
	delete(r.saved, id)
	return nil
}
