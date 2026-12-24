package ssh_test

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ssh"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn/sshtest"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shell runs the command with sh, as sshd does.
func shell(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) uint32 {
	cmd := exec.CommandContext(ctx, "sh", "-c", command) //nolint:gosec // commands of these tests
	cmd.Stdout, cmd.Stderr = stdout, stderr
	in, err := cmd.StdinPipe()
	if err != nil || cmd.Start() != nil {
		return 255
	}
	go func() {
		_, _ = io.Copy(in, stdin)
		_ = in.Close()
	}()
	_ = cmd.Wait()
	return uint32(cmd.ProcessState.ExitCode()) //nolint:gosec // 0 to 255
}

func options(hosts ...string) ssh.Options {
	return ssh.Options{Conn: sshtest.AllowLoopback(), AllowedHosts: hosts}
}

func run(t *testing.T, server *sshtest.Server, opts ssh.Options, data map[string]any) workflow.FunctionOutput {
	t.Helper()
	return cloudtest.Run(t, ssh.New(cloudtest.NewStore(), opts), ssh.ExecFunctionID, server.Input(data))
}

func TestExec_ReturnsOutputAndExitCode(t *testing.T) {
	server := sshtest.Start(t, shell)

	ok := run(t, server, options("127.0.0.1"), map[string]any{"command": "cat; echo warn >&2", "stdin": "hello"})
	require.Equal(t, workflow.FunctionSuccess, ok.Status, ok.Data)
	assert.Equal(t, 0, ok.Data["exitCode"])
	assert.Equal(t, "hello", ok.Data["stdout"])
	assert.Equal(t, "warn\n", ok.Data["stderr"])
	assert.Equal(t, false, ok.Data["truncated"])

	failed := run(t, server, options("*"), map[string]any{"command": "echo partial; exit 3"})
	assert.Equal(t, workflow.FunctionError, failed.Status)
	assert.Equal(t, 3, failed.Data["exitCode"])
	assert.Equal(t, "partial\n", failed.Data["stdout"])
	assert.Contains(t, failed.Data["error"], "exit code 3")

	allowed := run(t, server, options("*"), map[string]any{"command": "exit 3", "allowFailure": true})
	assert.Equal(t, workflow.FunctionSuccess, allowed.Status)
	assert.Equal(t, 3, allowed.Data["exitCode"])
}

func TestExec_ArgsAreNeverRunByTheShell(t *testing.T) {
	server := sshtest.Start(t, shell)
	args := []any{"$(id)", "`id`", "a'; echo pwned; '", "two words", "line\nbreak", "", float64(20260001234), true}

	out := run(t, server, options("*"), map[string]any{"command": `printf '[%s]'`, "args": args})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "[$(id)][`id`][a'; echo pwned; '][two words][line\nbreak][][20260001234][true]", out.Data["stdout"])
}

func TestExec_CutsLongOutput(t *testing.T) {
	server := sshtest.Start(t, shell)
	opts := options("*")
	opts.MaxOutputBytes = 1000

	out := run(t, server, opts, map[string]any{"command": "head -c 5000000 /dev/zero | tr '\\0' x"})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, strings.Repeat("x", 1000), out.Data["stdout"])
	assert.Equal(t, true, out.Data["truncated"])
}

func TestExec_CommandThatIgnoresStdinSucceeds(t *testing.T) {
	server := sshtest.Start(t, shell)

	out := run(t, server, options("*"), map[string]any{"command": "true", "stdin": strings.Repeat("x", 8<<20)})

	assert.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
}

func TestExec_StopsAtTheTimeLimit(t *testing.T) {
	server := sshtest.Start(t, shell)
	start := time.Now()

	out := run(t, server, options("*"), map[string]any{"command": "exec sleep 30", "timeout": 1})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.Equal(t, ssh.ErrTimeout.Error(), out.Data["error"])
	assert.Less(t, time.Since(start), 10*time.Second)
}

func TestExec_Refuses(t *testing.T) {
	ran := make(chan string, 1)
	server := sshtest.Start(t, func(_ context.Context, command string, _ io.Reader, _, _ io.Writer) uint32 {
		ran <- command
		return 0
	})
	noLoopback := options("*")
	noLoopback.Conn = sshconn.Options{}

	for name, tt := range map[string]struct {
		opts ssh.Options
		more map[string]any
		want error
	}{
		"off by default":     {ssh.Options{Conn: sshtest.AllowLoopback()}, nil, ssh.ErrOff},
		"host not listed":    {options("10.0.0.5", "127.0.0.1:1"), nil, ssh.ErrHostNotAllowed},
		"private address":    {noLoopback, nil, sshconn.ErrAddressBlocked},
		"no command":         {options("*"), map[string]any{"command": " "}, ssh.ErrCommandRequired},
		"secret command":     {options("*"), map[string]any{"command": secrets.NewSecretValue("id")}, ssh.ErrCommandRequired},
		"secret in args":     {options("*"), map[string]any{"args": []any{secrets.NewSecretValue("x")}}, ssh.ErrBadArgs},
		"nested args":        {options("*"), map[string]any{"args": []any{map[string]any{}}}, ssh.ErrBadArgs},
		"args as text":       {options("*"), map[string]any{"args": "a b"}, ssh.ErrBadArgs},
		"null byte":          {options("*"), map[string]any{"args": []any{"a\x00b"}}, ssh.ErrBadArgs},
		"timeout over limit": {options("*"), map[string]any{"timeout": 601}, ssh.ErrBadTimeout},
		"literal password":   {options("*"), map[string]any{"password": sshtest.Password}, sshconn.ErrNotFromStore},
	} {
		t.Run(name, func(t *testing.T) {
			data := map[string]any{"command": "id"}
			for k, v := range tt.more {
				data[k] = v
			}
			out := run(t, server, tt.opts, data)
			assert.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want.Error())
		})
	}
	assert.Empty(t, ran, "no refused node may reach the server's shell")
}
