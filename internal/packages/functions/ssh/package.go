// Package ssh runs commands on a server over SSH. It is off until the operator lists the servers
// it may reach (ADR-0044). The connection rules are in internal/packages/sshconn (ADR-0043).
package ssh

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the ssh package
const PackageID = "fuse/pkg/ssh"

// ExecFunctionID is the id of the function that runs a command
const ExecFunctionID = "exec"

const (
	defaultTimeout   = time.Minute
	defaultMaxTime   = 10 * time.Minute
	defaultMaxOutput = 256 << 10
	anyHost          = "*"
)

// Options are the server settings of the package. The zero value refuses every command.
type Options struct {
	Conn sshconn.Options
	// AllowedHosts are the servers a node may run commands on, as "host" or "host:port". "*"
	// allows any server. Empty turns the package off.
	AllowedHosts []string
	// MaxTimeout caps the time limit a node may ask for. Zero means ten minutes.
	MaxTimeout time.Duration
	// MaxOutputBytes caps what is kept of stdout and of stderr. Zero means 256 KiB.
	MaxOutputBytes int
}

func (o Options) maxTimeout() time.Duration {
	if o.MaxTimeout > 0 {
		return o.MaxTimeout
	}
	return defaultMaxTime
}

func (o Options) maxOutput() int {
	if o.MaxOutputBytes > 0 {
		return o.MaxOutputBytes
	}
	return defaultMaxOutput
}

func (o Options) allows(target sshconn.Target) bool {
	return slices.ContainsFunc(o.AllowedHosts, func(allowed string) bool {
		allowed = strings.TrimSpace(allowed)
		return allowed == anyHost || strings.EqualFold(allowed, target.Host) || strings.EqualFold(allowed, target.Addr())
	})
}

type sshPkg struct {
	files *files.Store
	opts  Options
}

// New creates the ssh package. store may be nil, then stdinFile does not work.
func New(store *files.Store, opts Options) *workflow.Package {
	s := &sshPkg{files: store, opts: opts}
	command := cloud.Param("command", "string", "Command to run. It must be written in the schema: values go in args", nil)
	command.Required = true
	return workflow.NewPackage(PackageID, workflow.NewFunction(ExecFunctionID, cloud.Metadata(append(sshconn.Params(),
		command,
		cloud.Param("args", "[]any", "Arguments added after the command, each one quoted for a POSIX shell", nil),
		cloud.Param("stdin", "string", "Text sent to the command's standard input", nil),
		cloud.Param("stdinFile", "string", "Object store key of a file sent to standard input", nil),
		cloud.Param("allowFailure", "bool", "Succeed even when the exit code is not 0 (default false)", false),
		cloud.Param("timeout", "int", "Time limit in seconds (default "+strconv.Itoa(int(defaultTimeout.Seconds()))+")", int(defaultTimeout.Seconds())),
	), []workflow.ParameterSchema{
		cloud.Param("exitCode", "int", "Exit code of the command", nil),
		cloud.Param("stdout", "string", "Standard output", nil),
		cloud.Param("stderr", "string", "Standard error", nil),
		cloud.Param("truncated", "bool", "True when the output was longer than the limit and was cut", nil),
		cloud.Param("durationMs", "int", "How long the command took", nil),
	}), s.exec))
}
