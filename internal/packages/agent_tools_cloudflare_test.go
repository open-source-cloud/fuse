package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare"
	cfbrowser "github.com/open-source-cloud/fuse/internal/packages/functions/cloudflare/browser"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoCloudflareFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	for _, pkg := range cloudflare.New(nil, cloudflare.Options{}) {
		reg.Register(pkg)
	}
	reg.Register(cfbrowser.New(nil, cfbrowser.Options{}))

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
