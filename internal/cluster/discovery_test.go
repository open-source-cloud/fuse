package cluster

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type liveNodes struct {
	repositories.MemoryClaimRepository
	nodes []repositories.NodeAddress
}

func (r *liveNodes) LiveNodes(time.Duration) ([]repositories.NodeAddress, error) { return r.nodes, nil }

func TestDatabaseDiscovery_ReturnsTheNodesThatSentAHeartbeat(t *testing.T) {
	repo := &liveNodes{nodes: []repositories.NodeAddress{{Host: "10.0.0.7", Port: 15000}, {Host: "10.0.0.8", Port: 15001}}}

	peers, err := NewDatabaseDiscovery(repo, time.Minute).Peers(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []Peer{
		{Name: "fuse@10.0.0.7", Host: "10.0.0.7", Port: 15000},
		{Name: "fuse@10.0.0.8", Host: "10.0.0.8", Port: 15001},
	}, peers)
}

func TestDNSDiscovery_ReturnsANodePerAddress(t *testing.T) {
	d := NewDNSDiscovery("fuse.internal", 15000)
	d.lookup = func(_ context.Context, network, host string) ([]net.IP, error) {
		assert.Equal(t, "ip4", network)
		assert.Equal(t, "fuse.internal", host)
		return []net.IP{net.IPv4(10, 0, 0, 7), net.IPv4(10, 0, 0, 8)}, nil
	}

	peers, err := d.Peers(t.Context())

	require.NoError(t, err)
	assert.Equal(t, []Peer{
		{Name: "fuse@10.0.0.7", Host: "10.0.0.7", Port: 15000},
		{Name: "fuse@10.0.0.8", Host: "10.0.0.8", Port: 15000},
	}, peers)
}

func TestDNSDiscovery_ReturnsTheLookupError(t *testing.T) {
	d := NewDNSDiscovery("fuse.internal", 15000)
	lookupErr := errors.New("no such host")
	d.lookup = func(context.Context, string, string) ([]net.IP, error) { return nil, lookupErr }

	_, err := d.Peers(t.Context())

	assert.ErrorIs(t, err, lookupErr)
}

func TestAdvertiseHost_PrefersTheConfiguredOne(t *testing.T) {
	host, err := AdvertiseHost(&config.ClusterConfig{AdvertiseHost: "10.1.2.3"})

	require.NoError(t, err)
	assert.Equal(t, "10.1.2.3", host)
}
