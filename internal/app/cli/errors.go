package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

// Exit codes of the commands.
const (
	exitFailed = 1
	// exitUsage is a wrong option, argument or server name.
	exitUsage = 2
	// exitServer is a server that does not answer or refuses the key.
	exitServer = 3
	// exitRunFailed is a run that failed or was cancelled.
	exitRunFailed = 4
	// exitInterrupted is what shells use for Ctrl+C.
	exitInterrupted = 130
)

// exitError is an error with its own exit code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usageError(err error) error { return &exitError{code: exitUsage, err: err} }

// exitCode returns the exit code for the error of a command.
func exitCode(err error) int {
	var exit *exitError
	var unreachable *url.Error
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.code
	case errors.Is(err, cliconfig.ErrUnknownServer), strings.HasPrefix(err.Error(), "unknown command "): // cobra has no type for it
		return exitUsage
	case errors.As(err, &unreachable), fuse.IsUnauthorized(err), fuse.IsForbidden(err):
		return exitServer
	default:
		return exitFailed
	}
}

// explain adds what to do about an error of a server.
func explain(err error) string {
	var unreachable *url.Error
	message := plainMessage(err)
	switch {
	case errors.As(err, &unreachable):
		return fmt.Sprintf("%s\nRun fuse doctor to see what is wrong", message)
	case fuse.IsUnauthorized(err):
		return fmt.Sprintf("%s\nThe server refused the API key. Save another one with fuse servers add, or set %s", message, apiKeyEnv)
	case fuse.IsForbidden(err):
		return fmt.Sprintf("%s\nUse a key with that scope", message)
	case fuse.StatusCode(err) == http.StatusNotFound:
		return fmt.Sprintf("%s\nIf it should be there, check the server with fuse servers", message)
	default:
		return message
	}
}

// plainMessage leaves the request and the code out of an error the engine answered with: people
// did not write the request.
func plainMessage(err error) string {
	var apiErr *fuse.APIError
	if !errors.As(err, &apiErr) || apiErr.Message == "" {
		return err.Error()
	}
	return strings.Replace(err.Error(), apiErr.Error(), clean(apiErr.Message), 1)
}

// markUsageErrors gives wrong options and arguments of every command the exit code exitUsage.
func markUsageErrors(cmd *cobra.Command) {
	hint := func(cmd *cobra.Command, err error) error {
		return usageError(fmt.Errorf("%w\nSee: %s --help", err, cmd.CommandPath()))
	}
	cmd.SetFlagErrorFunc(hint)
	for _, child := range cmd.Commands() {
		if check := child.Args; check != nil {
			child.Args = func(cmd *cobra.Command, args []string) error {
				if err := check(cmd, args); err != nil {
					return hint(cmd, err)
				}
				return nil
			}
		}
		markUsageErrors(child)
	}
}
