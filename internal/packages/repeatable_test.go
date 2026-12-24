package packages

import (
	"net/http"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/data"
	"github.com/open-source-cloud/fuse/internal/packages/functions/debug"
	httppkg "github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/internal/packages/functions/logic"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent runs a repeatable tool again after a restart, so a function with effects must never
// be marked as one.
func TestRepeatable_OnlyFunctionsWithoutEffects(t *testing.T) {
	// Arrange
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(logic.New())
	reg.Register(debug.New())
	reg.Register(data.New())
	reg.Register(httppkg.New(nil))

	tests := map[string]bool{
		logic.PackageID + "/sum":       true,
		httppkg.PackageID + "/request": false,
	}

	// Act
	tools := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	// Assert
	for id, want := range tests {
		tool, ok := tools[id]
		require.True(t, ok, id)
		assert.Equal(t, want, tool.Repeatable, id)
	}
}

func TestMapToRegistryPackage_RepeatableRESTFunctions(t *testing.T) {
	tests := map[string]bool{
		http.MethodGet: true, "get": true, http.MethodHead: true,
		http.MethodPost: false, http.MethodPut: false, http.MethodPatch: false, http.MethodDelete: false,
	}
	for method, want := range tests {
		t.Run(method, func(t *testing.T) {
			// Arrange
			pkg := workflow.NewPackage("acme/api", workflow.NewFunction("call", workflow.FunctionMetadata{
				Transport: pkgtransport.REST,
				HTTP:      &workflow.HTTPOperation{Method: method},
			}, nil))

			// Act
			loaded := MapToRegistryPackage(pkg)

			// Assert
			for _, fn := range loaded.Functions {
				assert.Equal(t, want, fn.Metadata.Repeatable)
			}
		})
	}
}

// The engine runs a resumable step again after a restart. An agent is one, a request to somebody
// outside is not.
func TestMapToRegistryPackage_Resumable(t *testing.T) {
	// Arrange
	agents := MapToRegistryPackage(ai.New(nil, nil, nil, ai.Options{}))
	requests := MapToRegistryPackage(httppkg.New(nil))

	// Act and assert
	require.NotEmpty(t, agents.Functions)
	for id, fn := range agents.Functions {
		assert.True(t, fn.Metadata.Resumable, id)
	}
	for id, fn := range requests.Functions {
		assert.False(t, fn.Metadata.Resumable, id)
	}
}
