package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/ssh"
)

var (
	// ErrOff is returned when the operator has not turned the package on
	ErrOff = errors.New("running commands over SSH is off on this server (see SSH_EXEC_ALLOWED_HOSTS)")
	// ErrHostNotAllowed is returned for a server the operator did not list
	ErrHostNotAllowed = errors.New("this server is not in SSH_EXEC_ALLOWED_HOSTS")
	// ErrCommandRequired is returned when the command input is empty
	ErrCommandRequired = errors.New("command is required")
	// ErrBadArgs is returned when args is not a list of plain values
	ErrBadArgs = errors.New("args must be a list of texts, numbers or booleans")
	// ErrBadTimeout is returned for a time limit under a second or over the server's maximum
	ErrBadTimeout = errors.New("timeout is out of range")
	// ErrTimeout is returned when the time limit ends the command
	ErrTimeout = errors.New("the command passed its time limit, and may still be running on the server")
	// ErrCommandFailed is returned when the command ends with an exit code other than 0
	ErrCommandFailed = errors.New("the command failed")
)

// request is a checked exec node input
type request struct {
	target       sshconn.Target
	command      string
	stdin        []byte
	timeout      time.Duration
	allowFailure bool
}

// outcome is what a finished command left
type outcome struct {
	exitCode       int
	stdout, stderr *cappedBuffer
	duration       time.Duration
}

func (o *outcome) data() map[string]any {
	return map[string]any{
		"exitCode": o.exitCode, "stdout": o.stdout.text(), "stderr": o.stderr.text(),
		"truncated": o.stdout.cut || o.stderr.cut, "durationMs": int(o.duration.Milliseconds()),
	}
}

func (s *sshPkg) exec(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	req, err := s.requestFrom(execInfo)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(execInfo.Context(), req.timeout)
	defer cancel()

	out, err := s.run(ctx, execInfo.Input, req)
	// Who ran something where is worth a trace of its own. The command and its output are not
	// logged, because they can carry personal data.
	entry := log.Info().Str("workflowID", string(execInfo.WorkflowID)).Str("execID", execInfo.ExecID.String()).
		Str("server", req.target.Addr()).Str("username", req.target.Username)
	if err != nil {
		entry.Err(err).Msg("ssh command did not finish")
		return workflow.NewFunctionResultError(err)
	}
	entry.Int("exitCode", out.exitCode).Dur("duration", out.duration).Msg("ssh command finished")

	data := out.data()
	if out.exitCode != 0 && !req.allowFailure {
		data["error"] = fmt.Sprintf("%s with exit code %d", ErrCommandFailed, out.exitCode)
		return workflow.NewFunctionResult(workflow.FunctionError, data), nil
	}
	return workflow.NewFunctionResultSuccessWith(data), nil
}

func (s *sshPkg) requestFrom(execInfo *workflow.ExecutionInfo) (*request, error) {
	if len(s.opts.AllowedHosts) == 0 {
		return nil, ErrOff
	}
	input := execInfo.Input
	target, err := sshconn.TargetFrom(input)
	if err != nil {
		return nil, err
	}
	if !s.opts.allows(target) {
		return nil, fmt.Errorf("%s: %w", target.Addr(), ErrHostNotAllowed)
	}
	req := &request{target: target}
	if req.command, err = commandLine(input); err != nil {
		return nil, err
	}
	if req.timeout, err = s.timeoutFrom(input); err != nil {
		return nil, err
	}
	req.stdin, err = s.files.Load(execInfo.Context(), input.GetStr, files.Source{Key: "stdinFile", Text: "stdin"})
	if err != nil && !errors.Is(err, files.ErrNoSource) {
		return nil, err
	}
	req.allowFailure, _ = input.Get("allowFailure").(bool)
	return req, nil
}

func (s *sshPkg) timeoutFrom(input *workflow.FunctionInput) (time.Duration, error) {
	maximum := s.opts.maxTimeout()
	if input.Get("timeout") == nil {
		return min(defaultTimeout, maximum), nil
	}
	// Check the range in seconds first: a huge value would overflow time.Duration.
	secs := input.GetInt("timeout")
	if secs < 1 || int64(secs) > int64(maximum/time.Second) {
		return 0, fmt.Errorf("%w: use 1 to %d seconds", ErrBadTimeout, int64(maximum/time.Second))
	}
	return time.Duration(secs) * time.Second, nil
}

// commandLine adds the quoted args to the command.
func commandLine(input *workflow.FunctionInput) (string, error) {
	// A command from the secret store would hide from the schema's readers what the node runs.
	command, _ := input.Get("command").(string)
	if strings.TrimSpace(command) == "" {
		return "", ErrCommandRequired
	}
	args, err := argList(input.Get("args"))
	if err != nil {
		return "", err
	}
	var line strings.Builder
	line.WriteString(command)
	for _, arg := range args {
		line.WriteByte(' ')
		line.WriteString(quote(arg))
	}
	if strings.ContainsRune(line.String(), 0) {
		return "", ErrBadArgs
	}
	return line.String(), nil
}

func argList(value any) ([]string, error) {
	switch list := value.(type) {
	case nil:
		return nil, nil
	case []string:
		return list, nil
	case []any:
		out := make([]string, len(list))
		for i, item := range list {
			text, err := argText(item)
			if err != nil {
				return nil, err
			}
			out[i] = text
		}
		return out, nil
	default:
		return nil, ErrBadArgs
	}
}

func argText(item any) (string, error) {
	switch v := item.(type) {
	case string:
		return v, nil
	case secrets.SecretValue:
		// Command lines show in the server's process list.
		return "", fmt.Errorf("%w: send a secret in stdin", ErrBadArgs)
	case float64:
		// %v writes large numbers from JSON with an exponent.
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case bool, int, int64:
		return fmt.Sprint(v), nil
	default:
		return "", ErrBadArgs
	}
}

// quote makes text one word for a POSIX shell. Nothing is special between single quotes, and a
// single quote itself is written outside them.
func quote(text string) string {
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

func (s *sshPkg) run(ctx context.Context, input *workflow.FunctionInput, req *request) (*outcome, error) {
	client, err := sshconn.Dial(ctx, input, s.opts.Conn)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("open ssh session: %w", err)
	}
	defer func() { _ = session.Close() }()

	out := &outcome{stdout: &cappedBuffer{limit: s.opts.maxOutput()}, stderr: &cappedBuffer{limit: s.opts.maxOutput()}}
	session.Stdout, session.Stderr = out.stdout, out.stderr
	if len(req.stdin) > 0 {
		session.Stdin = bytes.NewReader(req.stdin)
	}
	start := time.Now()
	if err := session.Start(req.command); err != nil {
		return nil, fmt.Errorf("start the command: %w", err)
	}
	err = session.Wait()
	out.duration = time.Since(start)

	var exit *ssh.ExitError
	switch {
	case err == nil:
		return out, nil
	case errors.As(err, &exit):
		out.exitCode = exit.ExitStatus()
		return out, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, ErrTimeout
	case errors.Is(err, io.EOF):
		// The command ended with code 0 without reading all of its standard input.
		return out, nil
	default:
		return nil, fmt.Errorf("run the command: %w", err)
	}
}

// cappedBuffer keeps the first limit bytes and drops the rest, so the command never blocks on a
// full pipe and the engine never holds more than the limit.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
	cut   bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.limit-b.buf.Len())
	b.buf.Write(p[:keep])
	b.cut = b.cut || keep < len(p)
	return len(p), nil
}

func (b *cappedBuffer) text() string { return strings.ToValidUTF8(b.buf.String(), "\uFFFD") }
