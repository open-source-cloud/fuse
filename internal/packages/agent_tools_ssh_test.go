package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ssh"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/stretchr/testify/assert"
)

func TestListTools_NoSSHFunctions(t *testing.T) {
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(sftp.New(nil, sshconn.Options{}))
	reg.Register(ssh.New(nil, ssh.Options{AllowedHosts: []string{"*"}}))
	tools := NewAgentToolRegistry(reg)

	assert.Empty(t, tools.ListTools())

	_, err := tools.BoundTool(sftp.PackageID+"/"+sftp.GetFunctionID, []string{"host", "username", "hostKey", "password"})
	assert.ErrorIs(t, err, ErrNotBindable)

	_, err = tools.BoundTool(ssh.PackageID+"/"+ssh.ExecFunctionID, []string{"host", "username", "hostKey", "password", "command"})
	assert.ErrorIs(t, err, ErrNotBindable)
}
