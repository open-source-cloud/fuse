package packages

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	approvaldomain "github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/fiscal"
	"github.com/open-source-cloud/fuse/internal/packages/functions/media"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func slowToolsRegistry(t *testing.T) *AgentToolRegistry {
	t.Helper()
	reg := newTestRegistry(t)
	for _, pkg := range []*workflow.Package{approval.New(approval.Options{}), ocr.New(ocr.Options{}), media.New(media.Options{}), fiscal.New(nil, nil, nil)} {
		reg.Register(pkg)
	}
	return NewAgentToolRegistry(reg)
}

func offeredInputs(params map[string]any) []string {
	properties := params["properties"].(map[string]any)
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Every entry must name a real function and real inputs, or it would silently offer less.
func TestSlowTools_MatchTheirFunctions(t *testing.T) {
	t.Parallel()
	registry := slowToolsRegistry(t)

	for id, tool := range slowTools {
		desc, err := registry.BoundTool(id, tool.bind)
		require.NoError(t, err, id)

		want := slices.Sorted(slices.Values(tool.inputs))
		assert.Equal(t, want, offeredInputs(desc.Parameters), id)
		assert.True(t, desc.Slow, id)
		assert.True(t, desc.OptIn, id)
		assert.NotEmpty(t, desc.Description, id)
	}
}

func TestSlowTools_NeedTheirInputsBound(t *testing.T) {
	t.Parallel()
	registry := slowToolsRegistry(t)
	offered := toolIDSet(registry.ListTools())

	for _, tt := range []struct {
		function string
		bound    []string
	}{
		{system.SubWorkflowFullFunctionID, []string{"input"}},
		{approvaldomain.RequestFullFunctionID, []string{"language"}},
		{ocr.PackageID + "/" + ocr.DatalabFunctionID, []string{"mode"}},
	} {
		_, err := registry.BoundTool(tt.function, tt.bound)
		require.ErrorIs(t, err, ErrNotBindable, tt.function)
		assert.NotContains(t, offered, tt.function)
	}
}

func TestSlowTools_ApprovalOffersNoAccountInputs(t *testing.T) {
	t.Parallel()

	desc, err := slowToolsRegistry(t).BoundTool(approvaldomain.RequestFullFunctionID, []string{"approvers", "message"})

	require.NoError(t, err)
	assert.Equal(t, []string{"expiresIn", "title"}, offeredInputs(desc.Parameters))
	assert.Equal(t, []string{"title"}, desc.Parameters["required"])
}

func TestSlowTools_AFunctionThatWorkersTake(t *testing.T) {
	t.Parallel()
	reg := newTestRegistry(t)
	reg.Register(workflow.NewPackage("acme/erp", workflow.NewFunction("find", workflow.FunctionMetadata{
		Transport: pkgtransport.Pull,
		Input:     workflow.InputMetadata{Parameters: []workflow.ParameterSchema{{Name: "order", Type: "string"}}},
	}, nil)))

	desc, ok := toolIDSet(NewAgentToolRegistry(reg).ListTools())["acme/erp/find"]

	require.True(t, ok)
	assert.True(t, desc.Slow)
	assert.True(t, desc.OptIn, "a node has to name it")
	assert.True(t, desc.Restartable)
	assert.Equal(t, []string{"order"}, offeredInputs(desc.Parameters))
}
