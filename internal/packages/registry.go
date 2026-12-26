// Package packages provide a MemoryRegistry for the workflow node packages
package packages

import (
	"fmt"
	"sync"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
)

type (
	// Registry defines the interface of a package Registry service
	Registry interface {
		Register(pkg *workflow.Package)
		Get(pkgID string) (*LoadedPackage, error)
		Has(pkgID string) bool
		// Unregister forgets a package that was deleted. One with functions in code stays.
		Unregister(pkgID string)
		List() ([]*LoadedPackage, error)
		// SetLoader sets where Get looks for a package that is not registered.
		SetLoader(load Loader)
	}

	// FileUser is a Registry whose rest functions can upload files by key.
	FileUser interface {
		UseFiles(store *files.Store)
	}
	// WorkerTasksUser is a Registry whose pull functions leave their steps for workers.
	WorkerTasksUser interface {
		UseWorkerTasks(tasks transport.WorkerTasks)
	}
	// Loader finds a stored package by ID.
	Loader func(pkgID string) (*workflow.Package, error)

	// MemoryRegistry is a MemoryRegistry for the packages
	MemoryRegistry struct {
		packages map[string]*LoadedPackage
		files    *files.Store
		tasks    transport.WorkerTasks
		mu       sync.RWMutex
		load     Loader
	}
)

// pkgRegistry is a global package registry
var pkgRegistry Registry

// NewPackageRegistry creates a new provider MemoryRegistry
func NewPackageRegistry() Registry {
	if pkgRegistry == nil {
		pkgRegistry = &MemoryRegistry{
			packages: make(map[string]*LoadedPackage),
		}
	}
	return pkgRegistry
}

// UseFiles sets the store that rest functions registered from now on read uploads from.
func (r *MemoryRegistry) UseFiles(store *files.Store) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files = store
}

// UseWorkerTasks sets where pull functions registered from now on leave their steps.
func (r *MemoryRegistry) UseWorkerTasks(tasks transport.WorkerTasks) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks = tasks
}

// Register registers a provider by id.
//
// A registration never downgrades or replaces an executable function with a weaker one.
// Data-only registrations (API round-trips via PUT /v1/packages, persistence reloads, and
// cluster replication) carry no function pointer (PackagedFunction.Function is json:"-"), so for
// those functions we keep the executable transport already registered from code. A code-backed
// (internal) function is only ever replaced by another code-backed function, and it is kept when
// the incoming package omits it, so a registration cannot point a built-in at a worker endpoint.
func (r *MemoryRegistry) Register(pkg *workflow.Package) {
	r.mu.Lock()
	defer r.mu.Unlock()

	incoming := mapToRegistryPackage(pkg, r.files, r.tasks)
	if existing, ok := r.packages[pkg.ID]; ok {
		for id, prev := range existing.Functions {
			fn, has := incoming.Functions[id]
			switch {
			case isCodeBacked(prev) && (!has || !isCodeBacked(fn)):
				incoming.Functions[id] = prev
			case has && fn.Transport == nil && prev.Transport != nil:
				incoming.Functions[id] = prev
			}
		}
	}

	log.Debug().Str("packageID", pkg.ID).Msg("Package registered")
	r.packages[pkg.ID] = incoming
}

func isCodeBacked(fn *LoadedFunction) bool {
	_, ok := fn.Transport.(*transport.InternalFunctionTransport)
	return ok
}

// Unregister forgets a package that was deleted. One with functions in code stays.
func (r *MemoryRegistry) Unregister(pkgID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pkg, ok := r.packages[pkgID]
	if !ok {
		return
	}
	for _, fn := range pkg.Functions {
		if isCodeBacked(fn) {
			return
		}
	}
	delete(r.packages, pkgID)
}

// SetLoader sets where Get looks for a package that is not registered.
func (r *MemoryRegistry) SetLoader(load Loader) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load = load
}

// Get returns a provider by id. A package another replica saved, or saved before this process
// started, is loaded from storage on first use.
func (r *MemoryRegistry) Get(pkgID string) (*LoadedPackage, error) {
	r.mu.RLock()
	pkg, exists := r.packages[pkgID]
	load := r.load
	r.mu.RUnlock()
	if exists {
		return pkg, nil
	}
	// A built-in package has its functions in code, which a stored copy does not carry.
	if load == nil || IsReservedID(pkgID) {
		return nil, ErrLoadedPackageNotFound
	}
	stored, err := load(pkgID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLoadedPackageNotFound, err)
	}
	r.Register(stored)

	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.packages[pkgID], nil
}

// Has returns true if the package is registered
func (r *MemoryRegistry) Has(pkgID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, exists := r.packages[pkgID]
	return exists
}

// List returns all the packages
func (r *MemoryRegistry) List() ([]*LoadedPackage, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	packages := make([]*LoadedPackage, 0, len(r.packages))
	for _, pkg := range r.packages {
		packages = append(packages, pkg)
	}
	return packages, nil
}
