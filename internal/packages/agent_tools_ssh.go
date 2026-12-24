package packages

import (
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/sftp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ssh"
)

// isSSHFunction reports whether fullID opens an SSH connection. Those functions take a password
// or a private key as input, and the server to send it to, so none is an agent tool (ADR-0043).
// ssh/exec must stay out for a second reason: a model must not run commands (ADR-0044).
func isSSHFunction(fullID string) bool {
	return strings.HasPrefix(fullID, sftp.PackageID+"/") || strings.HasPrefix(fullID, ssh.PackageID+"/")
}
