package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/resend"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoResendFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	for _, pkg := range resend.New(resend.Options{}) {
		reg.Register(pkg)
	}

	assert.Empty(t, NewAgentToolRegistry(reg).ListTools())
}
