package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/higgsfield"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoHiggsfieldFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(higgsfield.New(higgsfield.Options{}))

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
