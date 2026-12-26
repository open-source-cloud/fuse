package services

import (
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/internal/repositories"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type noInternalPackages struct{}

func (noInternalPackages) List() []*workflow.Package { return nil }

func workerPackage(id, endpoint string) *workflow.Package {
	return &workflow.Package{
		ID:       id,
		Endpoint: endpoint,
		Functions: []*workflow.PackagedFunction{{
			ID: "run",
			Metadata: workflow.FunctionMetadata{
				Transport: pkgtransport.HTTP,
				Input: workflow.InputMetadata{
					Parameters: []workflow.ParameterSchema{},
					Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
				},
				Output: workflow.OutputMetadata{Parameters: []workflow.ParameterSchema{}, Edges: []workflow.OutputEdgeMetadata{}},
			},
		}},
	}
}

func TestPackageService_Save_RejectsUnsafeRegistrations(t *testing.T) {
	transport.ConfigureHTTP(transport.HTTPOptions{Timeout: time.Minute, AllowedHosts: []string{"browser-worker"}})
	t.Cleanup(func() { transport.ConfigureHTTP(transport.HTTPOptions{Timeout: 5 * time.Minute}) })
	tests := []struct {
		name    string
		pkg     *workflow.Package
		wantErr error
	}{
		{name: "built-in namespace", pkg: workerPackage("fuse/pkg/http", "http://browser-worker:9100"), wantErr: packages.ErrReservedPackageID},
		{name: "system package", pkg: workerPackage("system", "http://browser-worker:9100"), wantErr: packages.ErrReservedPackageID},
		{name: "unlisted endpoint host", pkg: workerPackage("acme/browser", "http://attacker.example"), wantErr: transport.ErrEndpointNotAllowed},
		{name: "listed endpoint host", pkg: workerPackage("acme/browser", "http://browser-worker:9100")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := repositories.NewMemoryPackageRepository()
			svc := NewPackageService(repo, packages.NewPackageRegistry(), noInternalPackages{})

			_, err := svc.Save(tt.pkg)

			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			_, findErr := repo.FindByID(tt.pkg.ID)
			assert.Error(t, findErr, "a rejected package must not be stored")
		})
	}
}

func TestPackageService_LoadChanged_RegistersWhatAnotherReplicaSaved(t *testing.T) {
	repo := repositories.NewMemoryPackageRepository()
	registry := packages.NewPackageRegistry()
	svc := NewPackageService(repo, registry, noInternalPackages{})
	pkg := workerPackage("acme/changed", "http://worker:9100")
	require.NoError(t, repo.Save(pkg))

	require.NoError(t, svc.LoadChanged())
	require.True(t, registry.Has(pkg.ID))

	changed := workerPackage(pkg.ID, "http://worker:9100")
	changed.Functions[0].ID = "walk"
	require.NoError(t, repo.Save(changed))
	require.NoError(t, svc.LoadChanged())

	loaded, err := registry.Get(pkg.ID)
	require.NoError(t, err)
	assert.Contains(t, loaded.Functions, pkg.ID+"/walk")
	assert.NotContains(t, loaded.Functions, pkg.ID+"/run")
}

func TestPackageService_LoadChanged_ForgetsWhatAnotherReplicaDeleted(t *testing.T) {
	repo := repositories.NewMemoryPackageRepository()
	registry := packages.NewPackageRegistry()
	svc := NewPackageService(repo, registry, noInternalPackages{})
	pkg := workerPackage("acme/deleted", "http://worker:9100")
	_, err := svc.Save(pkg)
	require.NoError(t, err)
	builtin := workflow.NewPackage("fuse/pkg/kept", workflow.NewFunction("run", workflow.FunctionMetadata{Transport: pkgtransport.HTTP}, nil))
	registry.Register(builtin)

	require.NoError(t, repo.Delete(pkg.ID))
	require.NoError(t, svc.LoadChanged())

	assert.False(t, registry.Has(pkg.ID))
	assert.True(t, registry.Has(builtin.ID), "a built-in package whose row is not stored yet")
}

func TestPackageService_RegistryLoadsAStoredPackageOnFirstUse(t *testing.T) {
	repo := repositories.NewMemoryPackageRepository()
	registry := packages.NewPackageRegistry()
	NewPackageService(repo, registry, noInternalPackages{})
	require.NoError(t, repo.Save(workerPackage("acme/stored", "http://worker:9100")))

	loaded, err := registry.Get("acme/stored")
	require.NoError(t, err)
	assert.Contains(t, loaded.Functions, "acme/stored/run")

	_, err = registry.Get("acme/missing")
	assert.ErrorIs(t, err, packages.ErrLoadedPackageNotFound)
}
