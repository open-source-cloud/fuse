//go:build e2e && (e2e_restart || e2e_faults)

package e2e

import (
	"context"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func docker(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "docker", args...).CombinedOutput() //nolint:gosec // fixed arguments of the tests
	require.NoError(t, err, "docker %v: %s", args, out)
}
