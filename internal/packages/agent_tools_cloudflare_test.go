package packages

import (
	"testing"

	cfbrowser "github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare/browser"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoCloudflareFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(cfbrowser.New(nil, cfbrowser.Options{}))

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
