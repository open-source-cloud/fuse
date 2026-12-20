package brasilapi_test

import (
	"regexp"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/brasilapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var placeholder = regexp.MustCompile(`\{([^}]+)\}`)

func TestNew_RegistersOneFunctionPerEndpoint(t *testing.T) {
	pkg := brasilapi.New()

	assert.Equal(t, brasilapi.PackageID, pkg.ID)
	require.Len(t, pkg.Functions, len(brasilapi.Endpoints))
	require.NoError(t, pkg.Validate())

	for i, fn := range pkg.Functions {
		assert.Equal(t, brasilapi.Endpoints[i].ID, fn.ID)
		assert.NotNil(t, fn.Function, "function %s has no implementation", fn.ID)
	}
}

func TestEndpoints_HaveUniqueIDsAndSummaries(t *testing.T) {
	seen := make(map[string]struct{}, len(brasilapi.Endpoints))
	for _, ep := range brasilapi.Endpoints {
		_, dup := seen[ep.ID]
		assert.False(t, dup, "duplicate function id %s", ep.ID)
		seen[ep.ID] = struct{}{}
		assert.NotEmpty(t, ep.Summary, "endpoint %s has no summary", ep.ID)
		assert.Regexp(t, `^/`, ep.Path)
	}
}

func TestEndpoints_PathPlaceholdersMatchPathParams(t *testing.T) {
	for _, ep := range brasilapi.Endpoints {
		placeholders := map[string]struct{}{}
		for _, m := range placeholder.FindAllStringSubmatch(ep.Path, -1) {
			placeholders[m[1]] = struct{}{}
		}

		pathParams := map[string]struct{}{}
		for _, p := range ep.Params {
			assert.Contains(t, []brasilapi.Location{brasilapi.InPath, brasilapi.InQuery}, p.In, "%s.%s", ep.ID, p.Name)
			assert.NotEmpty(t, p.Description, "%s.%s has no description", ep.ID, p.Name)
			if p.In == brasilapi.InPath {
				assert.True(t, p.Required, "path param %s.%s must be required", ep.ID, p.Name)
				pathParams[p.Name] = struct{}{}
			}
		}

		assert.Equal(t, placeholders, pathParams, "endpoint %s", ep.ID)
	}
}

func TestEndpointMetadata_ListsParamsTimeoutAndOutputs(t *testing.T) {
	var cep brasilapi.Endpoint
	for _, ep := range brasilapi.Endpoints {
		if ep.ID == "cep-v2" {
			cep = ep
		}
	}
	require.Equal(t, "cep-v2", cep.ID)

	meta := cep.Metadata()

	require.Len(t, meta.Input.Parameters, 2)
	assert.Equal(t, "cep", meta.Input.Parameters[0].Name)
	assert.True(t, meta.Input.Parameters[0].Required)
	assert.Equal(t, "timeout", meta.Input.Parameters[1].Name)
	assert.False(t, meta.Input.Parameters[1].Required)
	require.Len(t, meta.Output.Parameters, 2)
	assert.Equal(t, "data", meta.Output.Parameters[0].Name)
	assert.Equal(t, "status", meta.Output.Parameters[1].Name)
}
