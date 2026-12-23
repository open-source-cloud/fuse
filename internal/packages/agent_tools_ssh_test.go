package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoSSHFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(sftp.New(nil, sshconn.Options{}))
	tools := NewAgentToolRegistry(reg)

	assert.Empty(t, tools.ListTools())

	_, err := tools.BoundTool(sftp.PackageID+"/"+sftp.GetFunctionID, []string{"host", "username", "hostKey", "password"})
	assert.ErrorIs(t, err, ErrNotBindable)
}
