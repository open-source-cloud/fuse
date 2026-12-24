// Package cluster finds the other Fuse nodes and carries small notices between them (ADR-0065).
package cluster

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

// Peer is another node. Without a Host, its name is resolved by the ergo registrar.
type Peer struct {
	Name string
	Host string
	Port uint16
}

// Discovery lists the nodes of the cluster. The list may contain the node that asks.
type Discovery interface {
	Peers(ctx context.Context) ([]Peer, error)
}

// NodeNameAt is the ergo name of the node at host, in the modes that find nodes by address.
func NodeNameAt(host string) string { return "fuse@" + host }

func peerAt(host string, port uint16) Peer {
	return Peer{Name: NodeNameAt(host), Host: host, Port: port}
}

// StaticDiscovery is a fixed list of node names.
type StaticDiscovery []string

// Peers returns the configured nodes.
func (d StaticDiscovery) Peers(context.Context) ([]Peer, error) {
	peers := make([]Peer, 0, len(d))
	for _, name := range d {
		peers = append(peers, Peer{Name: name})
	}
	return peers, nil
}

// DatabaseDiscovery finds the nodes by the heartbeats they already write for HA.
type DatabaseDiscovery struct {
	claims repositories.ClaimRepository
	lease  time.Duration
}

// NewDatabaseDiscovery returns the nodes that sent a heartbeat within lease.
func NewDatabaseDiscovery(claims repositories.ClaimRepository, lease time.Duration) *DatabaseDiscovery {
	return &DatabaseDiscovery{claims: claims, lease: lease}
}

// Peers returns the live nodes that accept connections.
func (d *DatabaseDiscovery) Peers(context.Context) ([]Peer, error) {
	nodes, err := d.claims.LiveNodes(d.lease)
	if err != nil {
		return nil, err
	}
	peers := make([]Peer, 0, len(nodes))
	for _, node := range nodes {
		peers = append(peers, peerAt(node.Host, node.Port))
	}
	return peers, nil
}

// DNSDiscovery finds the nodes by a name with one A record per node, such as an AWS Cloud Map
// service or a Kubernetes headless service.
type DNSDiscovery struct {
	name   string
	port   uint16
	lookup func(ctx context.Context, network, host string) ([]net.IP, error)
}

// NewDNSDiscovery looks up name. Every node accepts connections on the same port.
func NewDNSDiscovery(name string, port uint16) *DNSDiscovery {
	return &DNSDiscovery{name: name, port: port, lookup: net.DefaultResolver.LookupIP}
}

// Peers returns one node per address.
func (d *DNSDiscovery) Peers(ctx context.Context) ([]Peer, error) {
	ips, err := d.lookup(ctx, "ip4", d.name)
	if err != nil {
		return nil, fmt.Errorf("cluster: look up %s: %w", d.name, err)
	}
	peers := make([]Peer, 0, len(ips))
	for _, ip := range ips {
		peers = append(peers, peerAt(ip.String(), d.port))
	}
	return peers, nil
}

// AdvertiseHost is the address other nodes reach this one at: the configured one, or the address
// of the interface this machine uses to reach the network.
func AdvertiseHost(cfg *config.ClusterConfig) (string, error) {
	if cfg.AdvertiseHost != "" {
		return cfg.AdvertiseHost, nil
	}
	// Connecting a UDP socket sends nothing; it only makes the system choose the interface.
	// Listing the interfaces is not enough: a Fargate task also has a link-local one.
	conn, err := net.Dial("udp4", net.JoinHostPort("192.0.2.1", strconv.Itoa(int(cfg.AcceptorPort))))
	if err != nil {
		return "", fmt.Errorf("cluster: find this node's address (set CLUSTER_ADVERTISE_HOST): %w", err)
	}
	defer func() { _ = conn.Close() }()
	return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
}
