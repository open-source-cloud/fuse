package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/a2a"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoA2AFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(a2a.New(a2a.Options{}))
	tools := NewAgentToolRegistry(reg)

	assert.Empty(t, tools.ListTools())
	_, err := tools.BoundTool(a2a.PackageID+"/"+a2a.SendFunctionID, []string{"url", "token"})
	assert.ErrorIs(t, err, ErrNotBindable)
}
