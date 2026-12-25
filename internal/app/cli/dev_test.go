package cli

import (
	"net"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUseMemoryOnly_IgnoresTheEnvironment(t *testing.T) {
	cfg := &config.Config{Environment: "production"}
	cfg.Database.Driver = config.DBDriverMySQL
	cfg.ObjectStore.Driver = "s3"
	cfg.Secrets.Driver = "vault"
	cfg.HA.Enabled, cfg.Cluster.Enabled, cfg.APIAuth.Enabled = true, true, true
	cfg.Email.SMTPAddr = ":2525"

	useMemoryOnly(cfg)

	assert.Equal(t, "default", cfg.Environment)
	assert.Equal(t, devHost, cfg.Server.Host)
	assert.Equal(t, []string{devMemory, devMemory, devMemory}, []string{cfg.Database.Driver, cfg.ObjectStore.Driver, cfg.Secrets.Driver})
	assert.False(t, cfg.HA.Enabled || cfg.Cluster.Enabled || cfg.APIAuth.Enabled)
	assert.Empty(t, cfg.Email.SMTPAddr)
}

func TestPortIsFree(t *testing.T) {
	listener, err := net.Listen("tcp", net.JoinHostPort(devHost, "0"))
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)

	require.ErrorContains(t, portIsFree(t.Context(), port), "port "+port+" is in use")
	require.NoError(t, listener.Close())
	require.NoError(t, portIsFree(t.Context(), port))
}
