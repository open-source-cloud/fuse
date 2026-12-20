package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/stretchr/testify/assert"
)

func TestListTools_EmailParseOnly(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(email.New(email.Options{}))

	ids := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	assert.NotContains(t, ids, email.PackageID+"/"+email.SendFunctionID)
	assert.Contains(t, ids, email.PackageID+"/parse")
}
