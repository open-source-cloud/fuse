package playwright

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRemote_ChecksTheAddress(t *testing.T) {
	for _, address := range []string{"ws://b:9222", "wss://api.example.com/devtools?keep_alive=60000", "http://b:9222", "https://b"} {
		_, err := newRemote(address, "")
		require.NoError(t, err, address)
	}
	for _, address := range []string{"api.example.com", "ftp://b/x", "wss://", "wss://b/%zz?token=abc"} {
		_, err := newRemote(address, "")
		require.ErrorIs(t, err, ErrBadCDPURL, address)
		assert.NotContains(t, err.Error(), "abc")
	}
}

func TestRemote_RedactsAddressesAndToken(t *testing.T) {
	r, err := newRemote("wss://b/x?key=abc", "tok-1")
	require.NoError(t, err)

	got := r.redact("WebSocket error: WSS://b/x?key=abc 401\n<ws connecting> wss://b/x?key=abc with Bearer tok-1")

	assert.Equal(t, "WebSocket error: [address] 401\n<ws connecting> [address] with Bearer [token]", got)
}
