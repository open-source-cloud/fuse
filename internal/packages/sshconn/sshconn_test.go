package sshconn_test

import (
	"context"
	"net/netip"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn/sshtest"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func dial(t *testing.T, data map[string]any, opts sshconn.Options) error {
	t.Helper()
	input, err := workflow.NewFunctionInputWith(data)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := sshconn.Dial(ctx, input, opts)
	if err == nil {
		_ = client.Close()
	}
	return err
}

func TestDial_SignsIn(t *testing.T) {
	server := sshtest.Start(t, nil)
	line := string(ssh.MarshalAuthorizedKey(server.HostKey))
	other := string(ssh.MarshalAuthorizedKey(sshtest.Start(t, nil).HostKey))

	for name, more := range map[string]map[string]any{
		"password":                {},
		"private key":             {"password": nil, "privateKey": secrets.NewSecretValue(server.ClientKey)},
		"port from JSON":          {"port": float64(server.Port)},
		"known_hosts line":        {"hostKey": "# a comment\n[127.0.0.1]:2222 " + line},
		"fingerprint":             {"hostKey": ssh.FingerprintSHA256(server.HostKey)},
		"second of two host keys": {"hostKey": other + line},
	} {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, dial(t, server.Input(more), sshtest.AllowLoopback()))
		})
	}
}

func TestDial_Refuses(t *testing.T) {
	server := sshtest.Start(t, nil)
	other := sshtest.Start(t, nil)

	for name, tt := range map[string]struct {
		more map[string]any
		want error
	}{
		"no host":                 {map[string]any{"host": nil}, sshconn.ErrHostRequired},
		"bad port":                {map[string]any{"port": 70000}, sshconn.ErrBadPort},
		"no username":             {map[string]any{"username": nil}, sshconn.ErrUsernameRequired},
		"no host key":             {map[string]any{"hostKey": nil}, sshconn.ErrHostKeyRequired},
		"unreadable host key":     {map[string]any{"hostKey": "yes"}, sshconn.ErrBadHostKey},
		"revoked host key":        {map[string]any{"hostKey": "@revoked * " + string(ssh.MarshalAuthorizedKey(server.HostKey))}, sshconn.ErrBadHostKey},
		"another host key":        {map[string]any{"hostKey": string(ssh.MarshalAuthorizedKey(other.HostKey))}, sshconn.ErrHostKeyMismatch},
		"another fingerprint":     {map[string]any{"hostKey": ssh.FingerprintSHA256(other.HostKey)}, sshconn.ErrHostKeyMismatch},
		"no credential":           {map[string]any{"password": nil}, sshconn.ErrNoAuth},
		"literal password":        {map[string]any{"password": sshtest.Password}, sshconn.ErrNotFromStore},
		"literal key beside pass": {map[string]any{"privateKey": server.ClientKey}, sshconn.ErrNotFromStore},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, dial(t, server.Input(tt.more), sshtest.AllowLoopback()), tt.want)
		})
	}

	t.Run("wrong password", func(t *testing.T) {
		err := dial(t, server.Input(map[string]any{"password": secrets.NewSecretValue("wrong-one")}), sshtest.AllowLoopback())
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "wrong-one")
	})
}

func TestDial_BlocksNonPublicAddresses(t *testing.T) {
	server := sshtest.Start(t, nil)
	elsewhere := sshconn.Options{AllowedPrivateNetworks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}

	assert.ErrorIs(t, dial(t, server.Input(nil), sshconn.Options{}), sshconn.ErrAddressBlocked)
	assert.ErrorIs(t, dial(t, server.Input(nil), elsewhere), sshconn.ErrAddressBlocked)
	// The check is on the resolved address, not on the name.
	assert.ErrorIs(t, dial(t, server.Input(map[string]any{"host": "localhost"}), sshconn.Options{}), sshconn.ErrAddressBlocked)
	assert.ErrorIs(t, dial(t, server.Input(map[string]any{"host": "169.254.169.254"}), elsewhere), sshconn.ErrAddressBlocked)
}
