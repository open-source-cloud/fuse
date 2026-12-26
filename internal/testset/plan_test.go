package testset

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages"
)

// A function that was renamed would silently stop running in tests.
func TestSafeFunctionsExist(t *testing.T) {
	registered := map[string]bool{}
	registry := packages.NewPackageRegistry()
	for _, pkg := range packages.NewInternal(llm.NewStaticRegistry(nil, ""), registry, nil).List() {
		for _, fn := range pkg.Functions {
			registered[pkg.ID+"/"+fn.ID] = true
		}
	}
	for id := range safeFunctions {
		assert.True(t, registered[id], id)
	}
	for id := range registered { // docs/AI-TESTS.md promises all of these
		if strings.HasPrefix(id, "fuse/pkg/data/") || strings.HasPrefix(id, "fuse/pkg/stats/") {
			assert.True(t, isSafe(id), id)
		}
	}
	for id := range fileInputs {
		assert.True(t, safeFunctions[id], id)
	}
}

func TestCheckAgent(t *testing.T) {
	sum := []any{"fuse/pkg/logic/sum"}
	tests := map[string]struct {
		args map[string]any
		ok   bool
	}{
		"safe tools":       {map[string]any{"allowedTools": sum}, true},
		"empty lists":      {map[string]any{"allowedTools": sum, "mcpServers": []any{}, "toolBindings": nil}, true},
		"every tool":       {map[string]any{}, false},
		"tool that sends":  {map[string]any{"allowedTools": []any{"fuse/pkg/logic/sum", "fuse/pkg/email/send"}}, false},
		"tool that writes": {map[string]any{"allowedTools": []any{"fuse/pkg/pdf/to-text"}}, false},
		"another agent":    {map[string]any{"allowedTools": []any{agentFunction}}, false},
		"slow tool":        {map[string]any{"allowedTools": []any{"fuse/pkg/fiscal/read-any-xml"}}, false},
		"other agents":     {map[string]any{"allowedTools": sum, "agents": []any{map[string]any{"schemaId": "x"}}}, false},
		"not a name":       {map[string]any{"allowedTools": []any{1}}, false},
		"mcp server":       {map[string]any{"allowedTools": sum, "mcpServers": []any{"x"}}, false},
		"bound tool":       {map[string]any{"allowedTools": sum, "toolBindings": []any{map[string]any{}}}, false},
		"own workflows":    {map[string]any{"allowedTools": sum, "workflows": map[string]any{}}, false},
		"odd bindings":     {map[string]any{"allowedTools": sum, "toolBindings": "x"}, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := checkAgent(tt.args)
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, errAgentTools)
			}
		})
	}
}

func TestWritesFile(t *testing.T) {
	assert.True(t, writesFile("fuse/pkg/pdf/to-text", map[string]any{"output": "a.txt"}))
	assert.False(t, writesFile("fuse/pkg/pdf/to-text", map[string]any{"output": ""}))
	assert.True(t, writesFile("fuse/pkg/data/sort", map[string]any{"output": "file"}))
	assert.True(t, writesFile("fuse/pkg/sheet/csv-read", map[string]any{"output": "file"}))
	assert.False(t, writesFile("fuse/pkg/data/sort", map[string]any{"output": "values"}))
	assert.False(t, writesFile("fuse/pkg/ai/chat", map[string]any{"output": "x"}))
}
