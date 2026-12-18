package openapi

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadPetstore(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/petstore.yaml")
	require.NoError(t, err)
	return raw
}

func functionByID(t *testing.T, pkg *workflow.Package, id string) *workflow.PackagedFunction {
	t.Helper()
	for _, fn := range pkg.Functions {
		if fn.ID == id {
			return fn
		}
	}
	t.Fatalf("function %q not found", id)
	return nil
}

func paramByName(params []workflow.ParameterSchema, name string) (workflow.ParameterSchema, bool) {
	for _, p := range params {
		if p.Name == name {
			return p, true
		}
	}
	return workflow.ParameterSchema{}, false
}

func TestConvert_PetstoreYAML_BuildsOneRestFunctionPerOperation(t *testing.T) {
	// Arrange
	raw := loadPetstore(t)

	// Act
	result, err := Convert(raw, Options{})

	// Assert
	require.NoError(t, err)
	pkg := result.Package
	assert.Equal(t, "swagger-petstore", pkg.ID)
	assert.Equal(t, "openapi", pkg.Tags["source"])
	ids := make([]string, 0, len(pkg.Functions))
	for _, fn := range pkg.Functions {
		ids = append(ids, fn.ID)
		assert.Equal(t, pkgtransport.REST, fn.Metadata.Transport)
		require.NotNil(t, fn.Metadata.HTTP)
		assert.Equal(t, "https://us.petstore.example.com/v1", fn.Metadata.HTTP.BaseURL)
	}
	assert.ElementsMatch(t, []string{"listPets", "createPet", "showPetById", "delete-pets-petId"}, ids)
	require.Len(t, result.Skipped, 1)
	assert.Equal(t, "/uploads", result.Skipped[0].Path)
	require.NoError(t, pkg.Validate())
}

func TestConvert_QueryHeaderAndRefParameters_BecomeTypedInputs(t *testing.T) {
	result, err := Convert(loadPetstore(t), Options{})
	require.NoError(t, err)

	fn := functionByID(t, result.Package, "listPets")
	op := fn.Metadata.HTTP
	assert.Equal(t, "GET", op.Method)
	assert.Equal(t, []workflow.HTTPParameter{
		{Input: "limit", Name: "limit", In: "query", Explode: true},
		{Input: "tags", Name: "tags", In: "query", Explode: false},
		{Input: "X-Request-ID", Name: "X-Request-ID", In: "header"},
	}, op.Parameters)

	limit, ok := paramByName(fn.Metadata.Input.Parameters, "limit")
	require.True(t, ok)
	assert.Equal(t, "int", limit.Type)
	assert.Equal(t, 20, limit.Default)
	tags, _ := paramByName(fn.Metadata.Input.Parameters, "tags")
	assert.Equal(t, "[]any", tags.Type)

	body, _ := paramByName(fn.Metadata.Output.Parameters, "body")
	assert.Equal(t, "[]any", body.Type)
	assert.Equal(t, "List all pets", fn.Tags["summary"])
}

func TestConvert_AllOfJSONBody_IsFlattenedIntoFields(t *testing.T) {
	result, err := Convert(loadPetstore(t), Options{})
	require.NoError(t, err)

	fn := functionByID(t, result.Package, "createPet")
	body := fn.Metadata.HTTP.Body
	require.NotNil(t, body)
	assert.Equal(t, "application/json", body.ContentType)
	assert.Empty(t, body.Input)
	assert.Equal(t, []workflow.HTTPBodyField{
		{Input: "name", Name: "name"},
		{Input: "status", Name: "status"},
		{Input: "tag", Name: "tag"},
	}, body.Fields)

	name, _ := paramByName(fn.Metadata.Input.Parameters, "name")
	assert.True(t, name.Required)
	status, _ := paramByName(fn.Metadata.Input.Parameters, "status")
	assert.False(t, status.Required)
	assert.Contains(t, status.Description, "One of: available, sold")

	out, _ := paramByName(fn.Metadata.Output.Parameters, "body")
	assert.Equal(t, "map[string]any", out.Type)
}

func TestConvert_SecuritySchemes_BecomeCredentialInputs(t *testing.T) {
	result, err := Convert(loadPetstore(t), Options{})
	require.NoError(t, err)

	list := functionByID(t, result.Package, "listPets")
	assert.Equal(t, []workflow.HTTPAuth{{Input: "bearerAuth", Scheme: "bearer"}}, list.Metadata.HTTP.Auth)
	bearer, _ := paramByName(list.Metadata.Input.Parameters, "bearerAuth")
	assert.True(t, bearer.Required, "the only way to authenticate is required")

	show := functionByID(t, result.Package, "showPetById")
	assert.Equal(t, []workflow.HTTPAuth{{Input: "apiKey", Scheme: "apiKey", In: "header", Name: "X-API-Key"}}, show.Metadata.HTTP.Auth)
	apiKey, _ := paramByName(show.Metadata.Input.Parameters, "apiKey")
	assert.False(t, apiKey.Required, "optional when the operation also allows anonymous access")
}

func TestConvert_PathLevelParameters_AreRequiredInputs(t *testing.T) {
	result, err := Convert(loadPetstore(t), Options{})
	require.NoError(t, err)

	fn := functionByID(t, result.Package, "delete-pets-petId")
	assert.Equal(t, "/pets/{petId}", fn.Metadata.HTTP.Path)
	petID, ok := paramByName(fn.Metadata.Input.Parameters, "petId")
	require.True(t, ok)
	assert.True(t, petID.Required)
}

func TestConvert_Options_OverridePackageIDBaseURLAndFilter(t *testing.T) {
	result, err := Convert(loadPetstore(t), Options{
		PackageID:  "acme/pets",
		BaseURL:    "http://localhost:8080",
		Operations: []string{"listPets"},
	})
	require.NoError(t, err)

	assert.Equal(t, "acme/pets", result.Package.ID)
	require.Len(t, result.Package.Functions, 1)
	assert.Equal(t, "http://localhost:8080", result.Package.Functions[0].Metadata.HTTP.BaseURL)
}

func TestConvert_OpenAPI31JSON_RelativeServerResolvesAgainstSourceURL(t *testing.T) {
	// Arrange: 3.1 allows type lists such as ["string", "null"].
	raw := []byte(`{
		"openapi": "3.1.0",
		"info": {"title": "Notes", "version": "2"},
		"servers": [{"url": "/api"}],
		"paths": {
			"/notes": {
				"post": {
					"operationId": "notes.create",
					"requestBody": {"content": {"application/json": {"schema": {"oneOf": [{"type": "object"}, {"type": "string"}]}}}},
					"parameters": [{"name": "body", "in": "query", "schema": {"type": ["string", "null"]}}]
				}
			}
		}
	}`)

	// Act
	result, err := Convert(raw, Options{SourceURL: "https://notes.example.com/openapi.json"})

	// Assert
	require.NoError(t, err)
	fn := result.Package.Functions[0]
	assert.Equal(t, "notes_create", fn.ID)
	assert.Equal(t, "https://notes.example.com/api", fn.Metadata.HTTP.BaseURL)
	query, _ := paramByName(fn.Metadata.Input.Parameters, "body")
	assert.Equal(t, "string", query.Type)
	assert.Equal(t, "request_body", fn.Metadata.HTTP.Body.Input, "a whole body input must not collide with the query parameter")
}

func TestConvert_NoServer_RequiresBaseURLInput(t *testing.T) {
	raw := []byte(`{"openapi": "3.0.0", "info": {"title": "x"}, "paths": {"/a": {"get": {}}}}`)

	result, err := Convert(raw, Options{})

	require.NoError(t, err)
	base, ok := paramByName(result.Package.Functions[0].Metadata.Input.Parameters, "baseUrl")
	require.True(t, ok)
	assert.True(t, base.Required)
}

func TestConvert_InvalidDocuments_ReturnErrors(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want error
	}{
		{"not yaml", "{{", ErrInvalidDocument},
		{"swagger 2", `swagger: "2.0"`, ErrInvalidDocument},
		{"no version", `info: {title: x}`, ErrInvalidDocument},
		{"no operations", `{"openapi": "3.0.0", "info": {"title": "x"}, "paths": {}}`, ErrNoOperations},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Convert([]byte(tt.raw), Options{})
			assert.ErrorIs(t, err, tt.want)
		})
	}
}

func specWithBodySchemas(schemas string) []byte {
	return []byte(`{"openapi":"3.0.3","info":{"title":"Loop","version":"1"},"servers":[{"url":"https://api.example.com"}],
"paths":{"/a":{"post":{"operationId":"postA","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}},
"responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}},
"components":{"schemas":{` + schemas + `}}}`)
}

func TestConvert_SelfReferencingAllOf_FinishesFast(t *testing.T) {
	// Arrange: A is all of itself four times; without cycle detection this is 4^17 merges.
	raw := specWithBodySchemas(`"A":{"allOf":[{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/A"},
{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/A"},{"type":"object","properties":{"name":{"type":"string"}}}]}`)
	done := make(chan struct{})
	var result *Result
	var err error

	// Act
	go func() {
		result, err = Convert(raw, Options{})
		close(done)
	}()

	// Assert
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Convert did not finish on a self-referencing allOf")
	}
	require.NoError(t, err)
	fn := functionByID(t, result.Package, "postA")
	_, hasName := paramByName(fn.Metadata.Input.Parameters, "name")
	assert.True(t, hasName)
}

func TestConvert_WideAllOfChain_IsMemoized(t *testing.T) {
	// Arrange: S0 is all of S1 four times, S1 all of S2 four times, ... 30 levels deep.
	var b strings.Builder
	b.WriteString(`"A":{"$ref":"#/components/schemas/S0"}`)
	for i := range 30 {
		next := fmt.Sprintf(`{"$ref":"#/components/schemas/S%d"}`, i+1)
		fmt.Fprintf(&b, `,"S%d":{"allOf":[%s,%s,%s,%s]}`, i, next, next, next, next)
	}
	b.WriteString(`,"S30":{"type":"object","properties":{"leaf":{"type":"string"}}}`)
	start := time.Now()

	// Act
	result, err := Convert(specWithBodySchemas(b.String()), Options{})

	// Assert
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
	_, hasLeaf := paramByName(functionByID(t, result.Package, "postA").Metadata.Input.Parameters, "leaf")
	assert.True(t, hasLeaf)
}

func TestConvert_TooDeepAllOf_ReturnsError(t *testing.T) {
	// Arrange: 40 nested inline allOf levels, past maxFlattenDepth.
	schema := `{"type":"object","properties":{"leaf":{"type":"string"}}}`
	for range 40 {
		schema = `{"allOf":[` + schema + `]}`
	}

	// Act
	_, err := Convert(specWithBodySchemas(`"A":`+schema), Options{})

	// Assert
	require.ErrorIs(t, err, ErrInvalidDocument)
	assert.Contains(t, err.Error(), "too deep or too large")
}
