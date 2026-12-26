package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/elevenlabs"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoElevenLabsFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(elevenlabs.New(elevenlabs.Options{}))

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
