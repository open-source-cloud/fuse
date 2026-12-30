package config_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClusterConfig_PeerNodeNames_Empty(t *testing.T) {
	var c config.ClusterConfig
	assert.Nil(t, c.PeerNodeNames())
}

func TestClusterConfig_PeerNodeNames_TrimsAndSkipsEmpty(t *testing.T) {
	c := config.ClusterConfig{PeerNodesCSV: " a@h1 , ,b@h2 "}
	assert.Equal(t, []string{"a@h1", "b@h2"}, c.PeerNodeNames())
}

func TestClusterConfig_EtcdEndpointsList_Empty(t *testing.T) {
	var c config.ClusterConfig
	assert.Nil(t, c.EtcdEndpointsList())
}

func TestClusterConfig_EtcdEndpointsList_Trims(t *testing.T) {
	c := config.ClusterConfig{EtcdEndpointsCSV: " http://a:2379 , http://b:2379 "}
	assert.Equal(t, []string{"http://a:2379", "http://b:2379"}, c.EtcdEndpointsList())
}

func TestClusterConfig_DiscoveryModeNormalized_Default(t *testing.T) {
	var c config.ClusterConfig
	assert.Equal(t, config.ClusterDiscoveryModeStatic, c.DiscoveryModeNormalized())
	etcdMode := config.ClusterConfig{DiscoveryMode: "ETCD"}
	assert.Equal(t, config.ClusterDiscoveryModeEtcd, etcdMode.DiscoveryModeNormalized())
}

// workerTasks is a valid value, for tests of other settings.
var workerTasks = config.WorkerTasksConfig{Lease: time.Minute, MaxDeliveries: 3, TakeTimeout: time.Hour}

func TestConfigValidate_WorkerTasks(t *testing.T) {
	for name, change := range map[string]func(*config.WorkerTasksConfig){
		"lease":        func(c *config.WorkerTasksConfig) { c.Lease = 0 },
		"deliveries":   func(c *config.WorkerTasksConfig) { c.MaxDeliveries = 0 },
		"take timeout": func(c *config.WorkerTasksConfig) { c.TakeTimeout = -time.Hour },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Config{Replay: config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks}
			require.NoError(t, cfg.Validate())

			change(&cfg.WorkerTasks)

			assert.ErrorContains(t, cfg.Validate(), "WORKER_TASKS_LEASE")
		})
	}
}

func TestConfig_Validate_EtcdRequiresEndpoints(t *testing.T) {
	c := &config.Config{
		Cluster: config.ClusterConfig{
			Enabled:       true,
			DiscoveryMode: config.ClusterDiscoveryModeEtcd,
		},
		Replay: config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks,
	}
	assert.Error(t, c.Validate())

	c.Cluster.EtcdEndpointsCSV = "http://localhost:2379"
	assert.NoError(t, c.Validate())
}

func TestConfigValidate_APIAuthAdminKeyLength(t *testing.T) {
	c := &config.Config{Replay: config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks}
	c.APIAuth.AdminKey = "short"
	assert.Error(t, c.Validate())

	c.APIAuth.AdminKey = strings.Repeat("k", config.MinAdminKeyLength)
	assert.NoError(t, c.Validate())

	c.APIAuth.AdminKey = ""
	assert.NoError(t, c.Validate())
}

func TestLLMConfig_EnvPrefixParsing(t *testing.T) {
	t.Setenv("LLM_DEFAULT_PROVIDER", "openai")
	t.Setenv("LLM_OLLAMA_ENABLED", "true")
	t.Setenv("LLM_OLLAMA_BASE_URL", "http://localhost:11434/v1")
	t.Setenv("LLM_OLLAMA_MODEL", "llama3.1")
	t.Setenv("LLM_OPENAI_ENABLED", "true")
	t.Setenv("LLM_OPENAI_API_KEY", "sk-test")
	t.Setenv("LLM_OPENAI_MODEL", "gpt-4o")
	t.Setenv("LLM_OPENAI_TEMPERATURE", "0.2")

	var cfg config.LLMConfig
	require.NoError(t, env.Parse(&cfg))

	assert.Equal(t, "openai", cfg.DefaultProvider)

	assert.True(t, cfg.Ollama.Enabled)
	assert.Equal(t, "http://localhost:11434/v1", cfg.Ollama.BaseURL)
	assert.Equal(t, "llama3.1", cfg.Ollama.Model)

	assert.True(t, cfg.OpenAI.Enabled)
	assert.Equal(t, "sk-test", cfg.OpenAI.APIKey)
	assert.Equal(t, "gpt-4o", cfg.OpenAI.Model)
	assert.InDelta(t, 0.2, cfg.OpenAI.Temperature, 0.0001)

	// Unset providers default to disabled.
	assert.False(t, cfg.Anthropic.Enabled)
}

func TestDatabaseConfig_PostgresDSNFallsBackToDatabaseURL(t *testing.T) {
	tests := []struct {
		name        string
		postgresDSN string
		databaseURL string
		want        string
	}{
		{
			name:        "DB_POSTGRES_DSN wins when both are set",
			postgresDSN: "postgres://explicit@localhost:5432/fuse",
			databaseURL: "postgresql://injected@cloud/main",
			want:        "postgres://explicit@localhost:5432/fuse",
		},
		{
			name:        "DATABASE_URL is used when DB_POSTGRES_DSN is unset",
			databaseURL: "postgresql://injected@cloud/main?sslmode=require",
			want:        "postgresql://injected@cloud/main?sslmode=require",
		},
		{
			name: "empty when neither is set",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DB_POSTGRES_DSN", tt.postgresDSN)
			t.Setenv("DATABASE_URL", tt.databaseURL)

			var cfg config.DatabaseConfig
			require.NoError(t, env.Parse(&cfg))

			assert.Equal(t, tt.want, cfg.PostgresDSN)
		})
	}
}

func TestServerConfig_HostDefaultsToAllInterfaces(t *testing.T) {
	t.Setenv("PORT", "0")
	var c config.ServerConfig
	require.NoError(t, env.Parse(&c))
	// An empty host makes net.Listen bind every interface, IPv6 included.
	assert.Empty(t, c.Host)
}

func TestSSHConfig_AllowedPrivateNetworks(t *testing.T) {
	t.Setenv("SSH_ALLOWED_PRIVATE_NETWORKS", "10.0.0.0/8,192.168.1.10/32")
	var c config.SSHConfig
	require.NoError(t, env.Parse(&c))
	assert.Equal(t, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.1.10/32")}, c.AllowedPrivateNetworks)

	t.Setenv("SSH_ALLOWED_PRIVATE_NETWORKS", "10.0.0.0")
	assert.Error(t, env.Parse(&config.SSHConfig{}))
}

func TestConfigValidate_Retention(t *testing.T) {
	tests := []struct {
		name     string
		period   time.Duration
		archive  time.Duration
		chats    time.Duration
		memories time.Duration
		interval time.Duration
		wantErr  string
	}{
		{name: "off", period: 0},
		{name: "a month", period: 720 * time.Hour, interval: time.Hour},
		{name: "too short", period: time.Minute, interval: time.Hour, wantErr: "EXECUTION_RETENTION"},
		{name: "negative", period: -time.Hour, interval: time.Hour, wantErr: "EXECUTION_RETENTION"},
		{name: "only conversations", chats: 720 * time.Hour, interval: time.Hour},
		{name: "conversations too short", chats: time.Minute, interval: time.Hour, wantErr: "CONVERSATION_RETENTION"},
		{name: "conversations without an interval", chats: time.Hour, wantErr: "EXECUTION_CLEANUP_INTERVAL"},
		{name: "only memories", memories: 720 * time.Hour, interval: time.Hour},
		{name: "memories too short", memories: time.Minute, interval: time.Hour, wantErr: "AGENT_MEMORY_RETENTION"},
		{name: "archived for most of the time", period: 1440 * time.Hour, archive: 168 * time.Hour, interval: time.Hour},
		{name: "archived forever", archive: 168 * time.Hour, interval: time.Hour},
		{name: "archived too soon", archive: time.Minute, interval: time.Hour, wantErr: "EXECUTION_ARCHIVE_AFTER"},
		{name: "deleted before it is archived", period: 168 * time.Hour, archive: 168 * time.Hour, interval: time.Hour, wantErr: "shorter than EXECUTION_RETENTION"},
		{name: "archived without an interval", archive: time.Hour, wantErr: "EXECUTION_CLEANUP_INTERVAL"},
		{name: "no interval", period: time.Hour, wantErr: "EXECUTION_CLEANUP_INTERVAL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{
				Retention: config.RetentionConfig{Period: tt.period, ArchiveAfter: tt.archive, Conversations: tt.chats, Memories: tt.memories, CleanupInterval: tt.interval},
				Replay:    config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks,
			}

			err := cfg.Validate()

			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestConfigValidate_OrphanAge(t *testing.T) {
	for age, valid := range map[time.Duration]bool{
		0: true, config.MinOrphanAge: true, time.Hour: false, -time.Hour: false,
	} {
		cfg := config.Config{Replay: config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks, ObjectStore: config.ObjectStoreConfig{OrphanAge: age}}
		if valid {
			assert.NoError(t, cfg.Validate(), age)
		} else {
			assert.ErrorContains(t, cfg.Validate(), "OBJECT_STORE_ORPHAN_AGE", age)
		}
	}
}

func TestConfigValidate_AnthropicPromptCache(t *testing.T) {
	for ttl, valid := range map[string]bool{"": true, "5m": true, "1h": true, "10m": false} {
		cfg := config.Config{Replay: config.ReplayConfig{Concurrency: 5}, WorkerTasks: workerTasks, LLM: config.LLMConfig{AnthropicPromptCache: ttl}}
		if valid {
			assert.NoError(t, cfg.Validate(), ttl)
		} else {
			assert.ErrorContains(t, cfg.Validate(), "LLM_ANTHROPIC_PROMPT_CACHE", ttl)
		}
	}
}

func TestConfigValidate_ReplayConcurrency(t *testing.T) {
	assert.NoError(t, (&config.Config{Replay: config.ReplayConfig{Concurrency: 1}, WorkerTasks: workerTasks}).Validate())
	assert.ErrorContains(t, (&config.Config{}).Validate(), "REPLAY_CONCURRENCY")
}
