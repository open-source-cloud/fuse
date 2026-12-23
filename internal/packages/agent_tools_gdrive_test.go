package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/gdrive"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoGoogleDriveFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(gdrive.New(nil, gdrive.Options{}))

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
