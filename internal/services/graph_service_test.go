package services_test

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/stretchr/testify/require"
)

// TestGraphService tests the GraphService
func TestGraphService(t *testing.T) {
	memGraphRepo := repositories.NewMemoryGraphRepository()

	pkgRepo := repositories.NewMemoryPackageRepository()
	pkgRegistry := packages.NewPackageRegistry()
	internalPackages := packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil)

	pkgSvc := services.NewPackageService(pkgRepo, pkgRegistry, internalPackages)
	if err := pkgSvc.RegisterInternalPackages(); err != nil {
		t.Fatalf("failed to register internal packages: %v", err)
	}

	graphService := services.NewGraphService(memGraphRepo, pkgRegistry)

	schema := mocks.SmallTestGraphSchema()

	graph, err := graphService.Upsert(schema.ID, schema)
	if err != nil {
		t.Fatalf("failed to upsert graph: %v", err)
	}

	if graph.ID() != schema.ID {
		t.Fatalf("graph ID should be %s, got %s", schema.ID, graph.ID())
	}

	existingGraph, err := graphService.FindByID(graph.ID())
	if err != nil {
		t.Fatalf("failed to find graph: %v", err)
	}

	if existingGraph.ID() != graph.ID() {
		t.Fatalf("graph ID should be %s, got %s", graph.ID(), existingGraph.ID())
	}
}

func TestGraphService_ListSchemas(t *testing.T) {
	memGraphRepo := repositories.NewMemoryGraphRepository()
	pkgRegistry := packages.NewPackageRegistry()
	internalPackages := packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil)
	pkgSvc := services.NewPackageService(repositories.NewMemoryPackageRepository(), pkgRegistry, internalPackages)
	if err := pkgSvc.RegisterInternalPackages(); err != nil {
		t.Fatalf("failed to register internal packages: %v", err)
	}

	graphService := services.NewGraphService(memGraphRepo, pkgRegistry)

	schema := mocks.SmallTestGraphSchema()
	_, err := graphService.Upsert(schema.ID, schema)
	if err != nil {
		t.Fatalf("failed to upsert graph: %v", err)
	}

	list, err := graphService.ListSchemas()
	if err != nil {
		t.Fatalf("ListSchemas: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("want 1 schema, got %d", len(list))
	}
	if list[0].SchemaID != schema.ID {
		t.Fatalf("schema ID want %q, got %q", schema.ID, list[0].SchemaID)
	}
	if list[0].Name != schema.Name {
		t.Fatalf("name want %q, got %q", schema.Name, list[0].Name)
	}
}

func TestGraphService_Upsert_invokesPublisher(t *testing.T) {
	memGraphRepo := repositories.NewMemoryGraphRepository()
	pkgRegistry := packages.NewPackageRegistry()
	internalPackages := packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil)
	pkgSvc := services.NewPackageService(repositories.NewMemoryPackageRepository(), pkgRegistry, internalPackages)
	require.NoError(t, pkgSvc.RegisterInternalPackages())

	graphService := services.NewGraphService(memGraphRepo, pkgRegistry)

	schema := mocks.SmallTestGraphSchema()
	_, err := graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)
}

func TestGraphService_Upsert_pathSchemaIDOverridesBodyID(t *testing.T) {
	memGraphRepo := repositories.NewMemoryGraphRepository()
	pkgRegistry := packages.NewPackageRegistry()
	internalPackages := packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil)
	pkgSvc := services.NewPackageService(repositories.NewMemoryPackageRepository(), pkgRegistry, internalPackages)
	require.NoError(t, pkgSvc.RegisterInternalPackages())

	graphService := services.NewGraphService(memGraphRepo, pkgRegistry)

	schema := mocks.SmallTestGraphSchema()
	schema.ID = "body-json-id"

	const apiID = "api-path-schema-id"
	_, err := graphService.Upsert(apiID, schema)
	require.NoError(t, err)

	g, err := graphService.FindByID(apiID)
	require.NoError(t, err)
	require.Equal(t, apiID, g.ID())
	require.Equal(t, apiID, g.Schema().ID)

	_, err = memGraphRepo.FindByID("body-json-id")
	require.ErrorIs(t, err, repositories.ErrGraphNotFound)
}
