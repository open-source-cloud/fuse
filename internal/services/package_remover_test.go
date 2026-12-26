package services_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/transport"
	pkgwf "github.com/open-source-cloud/fuse/pkg/workflow"
)

const erpPackage = "acme/erp"

type removerFixture struct {
	services.PackageRemover
	packages  repositories.PackageRepository
	registry  packages.Registry
	graphs    repositories.GraphRepository
	workflows repositories.WorkflowRepository
}

func newRemoverFixture(t *testing.T) *removerFixture {
	t.Helper()
	f := &removerFixture{
		packages: repositories.NewMemoryPackageRepository(), registry: packages.NewPackageRegistry(),
		graphs: repositories.NewMemoryGraphRepository(), workflows: repositories.NewMemoryWorkflowRepository(),
	}
	f.registry.SetLoader(f.packages.FindByID)
	f.PackageRemover = services.NewPackageRemover(f.packages, f.registry, f.graphs, f.workflows)
	pkg := pkgwf.NewPackage(erpPackage, pkgwf.NewFunction("find", pkgwf.FunctionMetadata{Transport: transport.Pull}, nil))
	require.NoError(t, f.packages.Save(pkg))
	f.registry.Register(pkg)
	return f
}

// saveVersion saves a version of the workflow "orders", whose last step is the given function.
func (f *removerFixture) saveVersion(t *testing.T, version int, function string) *workflow.Graph {
	t.Helper()
	schema := mocks.SmallTestGraphSchema()
	schema.ID = "orders"
	schema.Nodes[len(schema.Nodes)-1].Function = function
	graph, err := workflow.NewGraph(schema)
	require.NoError(t, err)
	require.NoError(t, f.graphs.Save(graph))
	require.NoError(t, f.graphs.SaveVersion(&workflow.SchemaVersion{SchemaID: "orders", Version: version, Schema: schema.Clone(), IsActive: true}))
	return graph
}

func TestPackageRemover_DeletesAPackageThatNothingUses(t *testing.T) {
	f := newRemoverFixture(t)
	f.saveVersion(t, 1, "fuse/pkg/debug/nil")

	require.NoError(t, f.Delete(erpPackage))

	assert.False(t, f.registry.Has(erpPackage))
	_, err := f.registry.Get(erpPackage)
	require.ErrorIs(t, err, packages.ErrLoadedPackageNotFound)
	require.ErrorIs(t, f.Delete(erpPackage), repositories.ErrPackageNotFound)
}

func TestPackageRemover_KeepsBuiltInPackages(t *testing.T) {
	f := newRemoverFixture(t)

	for _, id := range []string{"fuse/pkg/logic", "system"} {
		assert.ErrorIs(t, f.Delete(id), packages.ErrReservedPackageID)
	}
}

func TestPackageRemover_KeepsAPackageOfASavedWorkflow(t *testing.T) {
	f := newRemoverFixture(t)
	f.saveVersion(t, 1, erpPackage+"/find")

	var inUse *services.PackageInUseError
	require.ErrorAs(t, f.Delete(erpPackage), &inUse)
	assert.Equal(t, []string{"orders"}, inUse.UsedBy)
	assert.True(t, f.registry.Has(erpPackage))

	require.NoError(t, f.graphs.Delete("orders", time.Now()))
	assert.NoError(t, f.Delete(erpPackage))
}

func TestPackageRemover_KeepsAPackageUntilTheExecutionsOfAnOldVersionEnd(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *removerFixture){
		"a new version without it": func(t *testing.T, f *removerFixture) { f.saveVersion(t, 2, "fuse/pkg/debug/nil") },
		"a deleted workflow":       func(t *testing.T, f *removerFixture) { require.NoError(t, f.graphs.Delete("orders", time.Now())) },
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newRemoverFixture(t)
			run := workflow.New(pkgwf.NewID(), f.saveVersion(t, 1, erpPackage+"/find"), "default")
			run.SetState(workflow.StateSleeping)
			require.NoError(t, f.workflows.Save(run))
			change(t, f)

			// Act and assert
			var inUse *services.PackageInUseError
			require.ErrorAs(t, f.Delete(erpPackage), &inUse)
			assert.Equal(t, []string{"orders"}, inUse.UsedBy)

			run.SetState(workflow.StateFinished)
			require.NoError(t, f.workflows.Save(run))
			assert.NoError(t, f.Delete(erpPackage))
		})
	}
}
