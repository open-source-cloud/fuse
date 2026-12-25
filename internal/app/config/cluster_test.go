package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigValidate_Cluster(t *testing.T) {
	ha := HAConfig{Enabled: true}
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{name: "off, whatever the mode", cfg: Config{Cluster: ClusterConfig{DiscoveryMode: "nope"}}},
		{name: "static with the default cookie", cfg: Config{Cluster: ClusterConfig{Enabled: true, Cookie: defaultClusterCookie}}},
		{name: "database", cfg: Config{HA: ha, Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "Database", Cookie: "s"}}},
		{name: "database without HA", cfg: Config{Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "database", Cookie: "s"}}, wantErr: "HA_ENABLED"},
		{name: "database with the default cookie", cfg: Config{HA: ha, Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "database", Cookie: defaultClusterCookie}}, wantErr: "CLUSTER_COOKIE"},
		{name: "dns without a name", cfg: Config{Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "dns", Cookie: "s"}}, wantErr: "CLUSTER_DNS_NAME"},
		{name: "redis needs no cookie", cfg: Config{Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "redis", RedisURL: "redis://r", Cookie: defaultClusterCookie}}},
		{name: "redis without an address", cfg: Config{Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "redis"}}, wantErr: "CLUSTER_REDIS_URL"},
		{name: "unknown mode", cfg: Config{Cluster: ClusterConfig{Enabled: true, DiscoveryMode: "consul"}}, wantErr: "CLUSTER_DISCOVERY_MODE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.Replay.Concurrency = 1
			tt.cfg.WorkerTasks = WorkerTasksConfig{Lease: 1, MaxDeliveries: 1, TakeTimeout: 1}
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
