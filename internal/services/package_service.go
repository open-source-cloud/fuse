package services

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// PackageOptions represents the options for the package service
	PackageOptions struct {
		Load bool
	}
	// PackageService represents the transactional and logical service to manage workflow.Package
	PackageService interface {
		FindAll(opts PackageOptions) ([]*workflow.Package, error)
		FindByID(id string, opts PackageOptions) (*workflow.Package, error)
		Save(pkg *workflow.Package) (*workflow.Package, error)
		RegisterInternalPackages() error
		// LoadChanged registers the packages saved since the last call, by any replica, and forgets the
		// deleted ones.
		LoadChanged() error
	}
	// DefaultPackageService is the default implementation of the PackageService interface
	DefaultPackageService struct {
		PackageService
		packageRepo      repositories.PackageRepository
		packageRegistry  packages.Registry
		internalPackages packages.InternalPackages

		loadMu sync.Mutex
		loaded map[string]time.Time // package ID to the save that is registered here
	}
)

// NewPackageService returns a new PackageService
func NewPackageService(packageRepo repositories.PackageRepository, packageRegistry packages.Registry, internalPackages packages.InternalPackages) PackageService {
	packageRegistry.SetLoader(packageRepo.FindByID)
	return &DefaultPackageService{
		loaded:           make(map[string]time.Time),
		packageRepo:      packageRepo,
		packageRegistry:  packageRegistry,
		internalPackages: internalPackages,
	}
}

// FindAll finds all packages
func (s *DefaultPackageService) FindAll(opts PackageOptions) ([]*workflow.Package, error) {
	pkgs, err := s.packageRepo.FindAll()
	if err != nil {
		return nil, err
	}

	// Register the packages if they are not already registered
	// Eager load the packages to avoid multiple calls to the repository
	if opts.Load {
		for _, pkg := range pkgs {
			if !s.packageRegistry.Has(pkg.ID) {
				s.packageRegistry.Register(pkg)
			}
		}
	}

	return pkgs, nil
}

// FindByID finds a package by ID
func (s *DefaultPackageService) FindByID(id string, opts PackageOptions) (*workflow.Package, error) {
	pkg, err := s.packageRepo.FindByID(id)
	if err != nil {
		return nil, err
	}

	// Register the package if it is not already registered
	// Eager load the package to avoid multiple calls to the repository
	if opts.Load && !s.packageRegistry.Has(id) {
		s.packageRegistry.Register(pkg)
	}

	return pkg, nil
}

// Save saves a package to the repository and registry if it is not already registered
func (s *DefaultPackageService) Save(pkg *workflow.Package) (*workflow.Package, error) {
	if err := pkg.Validate(); err != nil {
		return nil, err
	}
	if packages.IsReservedID(pkg.ID) {
		return nil, fmt.Errorf("%w: %s", packages.ErrReservedPackageID, pkg.ID)
	}
	if pkg.Endpoint != "" {
		if err := transport.CheckEndpoint(pkg.Endpoint); err != nil {
			return nil, err
		}
	}

	if err := s.packageRepo.Save(pkg); err != nil {
		return nil, err
	}

	s.packageRegistry.Register(pkg)

	return pkg, nil
}

// LoadChanged registers the packages saved since the last call, by any replica, and forgets the deleted
// ones. Built-in packages are left out: their functions are in code.
func (s *DefaultPackageService) LoadChanged() error {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()

	updated, err := s.packageRepo.UpdatedAt()
	if err != nil {
		return err
	}
	var failed []error
	// In order, so that the same packages always fail with the same message.
	for _, id := range slices.Sorted(maps.Keys(updated)) {
		at := updated[id]
		if packages.IsReservedID(id) || s.loaded[id].Equal(at) {
			continue
		}
		pkg, err := s.packageRepo.FindByID(id)
		if err != nil {
			failed = append(failed, fmt.Errorf("package %s: %w", id, err))
			continue
		}
		s.packageRegistry.Register(pkg)
		s.loaded[id] = at
	}
	return errors.Join(append(failed, s.forgetDeleted(updated))...)
}

// forgetDeleted unregisters the packages that are not stored any more. One that is saved in this moment
// may be forgotten too: the registry loads it again on its next use.
func (s *DefaultPackageService) forgetDeleted(stored map[string]time.Time) error {
	registered, err := s.packageRegistry.List()
	if err != nil {
		return err
	}
	for _, pkg := range registered {
		if _, ok := stored[pkg.ID]; !ok && !packages.IsReservedID(pkg.ID) {
			s.packageRegistry.Unregister(pkg.ID)
		}
	}
	maps.DeleteFunc(s.loaded, func(id string, _ time.Time) bool {
		_, ok := stored[id]
		return !ok
	})
	return nil
}

// RegisterInternalPackages registers the internal packages to the registry (always) and the
// repository (best-effort).
//
// Internal packages are compiled-in: their function pointers cannot be reconstructed from
// persistence (PackagedFunction.Function is json:"-"). Their availability on this node must
// therefore never depend on a database write succeeding. We register them in the in-memory
// registry FIRST and unconditionally, then persist to the repository best-effort for cross-node
// discovery/metadata.
//
// This decoupling is what prevents the HA startup race that left a node's registry without the
// real function: when several nodes upsert the same package rows concurrently, one transaction
// can lose a deadlock and fail; previously that skipped Register entirely, after which
// FindByID/FindAll(Load:true) would backfill a nil-fn copy decoded from Postgres and panic the
// worker on execute (workflow stuck "running" until the e2e timeout).
func (s *DefaultPackageService) RegisterInternalPackages() error {
	pkgs := s.internalPackages.List()

	for _, pkg := range pkgs {
		s.packageRegistry.Register(pkg)
	}

	wg := sync.WaitGroup{}
	wg.Add(len(pkgs))
	for _, pkg := range pkgs {
		go func(pkg *workflow.Package) {
			defer wg.Done()
			if err := s.packageRepo.Save(pkg); err != nil {
				log.Warn().Err(err).Msgf("failed to persist internal package %s (registered locally, available on this node)", pkg.ID)
			}
		}(pkg)
	}
	wg.Wait()

	return nil
}
