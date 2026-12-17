package services_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/openapi"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const notesSpec = `
openapi: 3.0.3
info: {title: Notes API, version: "1"}
servers: [{url: /api}]
paths:
  /notes/{id}:
    get:
      operationId: getNote
      parameters:
        - {name: id, in: path, required: true, schema: {type: integer}}
      responses:
        "200":
          description: A note
          content:
            application/json:
              schema: {type: object, properties: {text: {type: string}}}
`

func newOpenAPIImportFixture(t *testing.T) (services.OpenAPIImportService, repositories.PackageRepository, packages.Registry) {
	t.Helper()
	repo := repositories.NewMemoryPackageRepository()
	registry := packages.NewPackageRegistry()
	pkgSvc := services.NewPackageService(repo, registry, packages.NewInternal(llm.NewRegistry(nil, ""), registry, nil))
	return services.NewOpenAPIImportService(pkgSvc), repo, registry
}

// newNotesAPI serves the OpenAPI document and the API it describes from one test server.
func newNotesAPI(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write([]byte(notesSpec))
	})
	mux.HandleFunc("GET /api/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text": "note ` + r.PathValue("id") + `"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenAPIImportService_Import_FromURLSavesAndRegistersCallablePackage(t *testing.T) {
	// Arrange
	srv := newNotesAPI(t)
	svc, repo, registry := newOpenAPIImportFixture(t)

	// Act
	result, err := svc.Import(context.Background(), services.OpenAPIImport{
		SpecURL:   srv.URL + "/openapi.yaml",
		PackageID: "test/openapi-notes-url",
	})

	// Assert
	require.NoError(t, err)
	assert.Empty(t, result.Skipped)
	_, err = repo.FindByID("test/openapi-notes-url")
	require.NoError(t, err, "package must be persisted")

	loaded, err := registry.Get("test/openapi-notes-url")
	require.NoError(t, err)
	in, err := workflow.NewFunctionInputWith(map[string]any{"id": 42})
	require.NoError(t, err)
	out, err := loaded.ExecuteFunctionSync("test/openapi-notes-url/getNote",
		workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", in))
	require.NoError(t, err)
	assert.Equal(t, workflow.FunctionSuccess, out.Output.Status)
	assert.Equal(t, map[string]any{"text": "note 42"}, out.Output.Data["body"])
}

func TestOpenAPIImportService_Import_DryRunDoesNotSave(t *testing.T) {
	svc, repo, registry := newOpenAPIImportFixture(t)

	result, err := svc.Import(context.Background(), services.OpenAPIImport{
		Spec:      []byte(notesSpec),
		PackageID: "test/openapi-notes-dry",
		BaseURL:   "https://notes.example.com",
		DryRun:    true,
	})

	require.NoError(t, err)
	assert.Equal(t, "https://notes.example.com", result.Package.Functions[0].Metadata.HTTP.BaseURL)
	_, err = repo.FindByID("test/openapi-notes-dry")
	assert.ErrorIs(t, err, repositories.ErrPackageNotFound)
	assert.False(t, registry.Has("test/openapi-notes-dry"))
}

func TestOpenAPIImportService_Import_FetchFailures(t *testing.T) {
	srv := newNotesAPI(t)
	svc, _, _ := newOpenAPIImportFixture(t)

	tests := []struct {
		name    string
		specURL string
	}{
		{"not http", "file:///etc/passwd"},
		{"relative", "/openapi.yaml"},
		{"404", srv.URL + "/missing.yaml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Import(context.Background(), services.OpenAPIImport{SpecURL: tt.specURL})
			assert.ErrorIs(t, err, services.ErrOpenAPIFetch)
		})
	}
}

func TestOpenAPIImportService_Import_InvalidDocument(t *testing.T) {
	svc, _, _ := newOpenAPIImportFixture(t)

	_, err := svc.Import(context.Background(), services.OpenAPIImport{Spec: []byte(`swagger: "2.0"`)})

	assert.ErrorIs(t, err, openapi.ErrInvalidDocument)
}
