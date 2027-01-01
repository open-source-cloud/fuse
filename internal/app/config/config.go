// Package config App config
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"
)

// MinAdminKeyLength is the minimum length of API_AUTH_ADMIN_KEY.
const MinAdminKeyLength = 32

// Database drivers (DB_DRIVER).
const (
	// DBDriverPostgres is the driver value for PostgreSQL persistence.
	DBDriverPostgres = "postgres"
	// DBDriverMySQL is the driver value for MySQL 8 persistence.
	DBDriverMySQL = "mysql"
)

// Cluster discovery modes (CLUSTER_DISCOVERY_MODE).
const (
	ClusterDiscoveryModeStatic = "static"
	ClusterDiscoveryModeEtcd   = "etcd"
	// ClusterDiscoveryModeDatabase finds nodes by their HA heartbeats.
	ClusterDiscoveryModeDatabase = "database"
	// ClusterDiscoveryModeDNS finds nodes by a DNS name with one A record each.
	ClusterDiscoveryModeDNS = "dns"
	// ClusterDiscoveryModeRedis talks through Valkey or Redis, with no connection between nodes.
	ClusterDiscoveryModeRedis = "redis"

	defaultClusterCookie = "fuse-cluster-secret"
)

var config *Config

type (
	// Config represents the application configuration.
	Config struct {
		Name        string `env:"APP_NAME"`
		Environment string `env:"FUSE_ENVIRONMENT" envDefault:"default"`
		Params      ParamsConfig
		Server      ServerConfig
		Cluster     ClusterConfig
		Database    DatabaseConfig
		ObjectStore ObjectStoreConfig
		HA          HAConfig
		Idle        IdleConfig
		Retention   RetentionConfig
		Replay      ReplayConfig
		Idempotency IdempotencyConfig
		Otel        OtelConfig
		Metrics     MetricsConfig
		LLM         LLMConfig
		Secrets     SecretsConfig
		Cloud       CloudConfig
		SSH         SSHConfig
		Email       EmailConfig
		SQL         SQLConfig
		Files       FilesConfig
		PDF         PDFConfig
		OCR         OCRConfig
		Media       MediaConfig
		Workers     PackageWorkersConfig
		WorkerTasks WorkerTasksConfig
		Signals     SignalsConfig
		Concurrency ConcurrencyConfig
		APIAuth     APIAuthConfig
		MCP         MCPConfig
		Failure     FailureConfig
		RunEnd      RunEndConfig
		A2A         A2AConfig
		Sync        SyncConfig
	}

	// SyncConfig configures the callers that wait for the result of a workflow (ADR-0082).
	SyncConfig struct {
		// MaxWait is the longest a caller of the HTTP API or of a webhook waits. A longer wait is
		// cut to it. Keep it under the time after which a proxy in front cuts requests.
		MaxWait time.Duration `env:"SYNC_MAX_WAIT" envDefault:"15s"`
	}

	// FailureConfig configures the notices about failed workflows (ADR-0057).
	FailureConfig struct {
		// Notify is who to tell when a workflow without its own onFailure fails: a JSON list, as in
		// onFailure.notify. References resolve in FUSE_ENVIRONMENT.
		Notify string `env:"FAILURE_NOTIFY"`
	}

	// RunEndConfig configures the notices about runs that ended (ADR-0099).
	RunEndConfig struct {
		// Notify is which systems to tell about every run, besides those of its onEnd: a JSON list, as in
		// onEnd.notify. References resolve in FUSE_ENVIRONMENT.
		Notify string `env:"RUN_END_NOTIFY"`
	}

	// SQLConfig configures the sql package.
	SQLConfig struct {
		// AllowedDatabases names the MySQL databases workflows may use on the engine's own
		// server. Their user must have no access to the engine's database.
		AllowedDatabases []string `env:"SQL_ALLOWED_DATABASES" envSeparator:","`
	}

	// FilesConfig limits the files nodes exchange by key (ADR-0019).
	FilesConfig struct {
		// MaxSizeMB is the largest file a function reads or downloads. The file is held in memory.
		MaxSizeMB int `env:"FILES_MAX_SIZE_MB" envDefault:"100"`
		// MaxStreamSizeMB is the largest file a function reads or writes in parts, such as a file of
		// rows. It bounds storage and time, since these files are never held in memory.
		MaxStreamSizeMB int `env:"FILES_MAX_STREAM_SIZE_MB" envDefault:"10240"`
	}

	// PDFConfig limits the pdf package (ADR-0045).
	PDFConfig struct {
		// Timeout bounds the work on one file.
		Timeout time.Duration `env:"PDF_TIMEOUT" envDefault:"5m"`
		// MaxMemoryMB caps the memory of the sandbox one file is read in.
		MaxMemoryMB int `env:"PDF_MAX_MEMORY_MB" envDefault:"512"`
		// MaxConcurrent caps the files open at the same time.
		MaxConcurrent int `env:"PDF_MAX_CONCURRENT" envDefault:"2"`
	}

	// OCRConfig configures the ocr package (ADR-0045).
	OCRConfig struct {
		// TesseractPath is the program ocr/tesseract runs, looked up in PATH.
		TesseractPath string `env:"OCR_TESSERACT_PATH" envDefault:"tesseract"`
		// Timeout bounds one ocr node, Datalab jobs included.
		Timeout time.Duration `env:"OCR_TIMEOUT" envDefault:"30m"`
		// MaxConcurrent caps the Tesseract processes running at the same time. Each uses one CPU.
		MaxConcurrent int `env:"OCR_MAX_CONCURRENT" envDefault:"2"`
	}

	// MediaConfig configures the media package (ADR-0108).
	MediaConfig struct {
		// FFmpegPath and FFprobePath are the programs the media functions run, looked up in PATH.
		FFmpegPath  string `env:"MEDIA_FFMPEG_PATH" envDefault:"ffmpeg"`
		FFprobePath string `env:"MEDIA_FFPROBE_PATH" envDefault:"ffprobe"`
		// Timeout bounds the work of one node, without the wait for its turn.
		Timeout time.Duration `env:"MEDIA_TIMEOUT" envDefault:"30m"`
		// MaxConcurrent caps the media nodes working at the same time.
		MaxConcurrent int `env:"MEDIA_MAX_CONCURRENT" envDefault:"1"`
		// Threads is how many threads encode a video.
		Threads int `env:"MEDIA_THREADS" envDefault:"2"`
		// MaxMemoryMB caps the memory of FFmpeg, on Linux.
		MaxMemoryMB int `env:"MEDIA_MAX_MEMORY_MB" envDefault:"1024"`
		// MaxDiskMB caps the temporary files of one node.
		MaxDiskMB int `env:"MEDIA_MAX_DISK_MB" envDefault:"4096"`
		// MaxDuration is the longest video or audio a node makes.
		MaxDuration time.Duration `env:"MEDIA_MAX_DURATION" envDefault:"10m"`
		// BrowserURL is the DevTools address of the Chromium that draws animated pages (ADR-0111).
		BrowserURL string `env:"MEDIA_BROWSER_URL"`
		// BrowserToken is sent to BrowserURL as a bearer token, for hosted browsers.
		BrowserToken string `env:"MEDIA_BROWSER_TOKEN"`
		// BrowserTabs is how many tabs draw one video.
		BrowserTabs int `env:"MEDIA_BROWSER_TABS" envDefault:"2"`
		// BrowserPath is a Chromium of this machine, started for each video when BrowserURL is empty.
		BrowserPath string `env:"MEDIA_BROWSER_PATH"`
		// BrowserSandbox is off only where a container does not let Chromium make its sandbox.
		BrowserSandbox bool `env:"MEDIA_BROWSER_SANDBOX" envDefault:"true"`
		// WorkerURL is the address of a "fuse media-worker", which then does all the work (ADR-0114).
		WorkerURL string `env:"MEDIA_WORKER_URL"`
		// WorkerToken is the same in the engine and in the worker, which does not start without it.
		WorkerToken string `env:"MEDIA_WORKER_TOKEN"`
	}

	// EmailConfig configures the built-in SMTP receiver that feeds e-mail
	// triggers. It is off unless EMAIL_SMTP_ADDR is set.
	EmailConfig struct {
		// SMTPAddr is the listen address, for example ":2525". Empty disables it.
		SMTPAddr string `env:"EMAIL_SMTP_ADDR"`
		// Domain is the name the server announces in its greeting.
		Domain string `env:"EMAIL_SMTP_DOMAIN" envDefault:"localhost"`
		// MaxBytes is the largest message accepted.
		MaxBytes int64 `env:"EMAIL_SMTP_MAX_BYTES" envDefault:"26214400"`
		// MaxRecipients caps RCPT TO per message.
		MaxRecipients int `env:"EMAIL_SMTP_MAX_RECIPIENTS" envDefault:"50"`
		// TLSCertFile and TLSKeyFile, when both set, enable STARTTLS.
		TLSCertFile string `env:"EMAIL_SMTP_TLS_CERT_FILE"`
		TLSKeyFile  string `env:"EMAIL_SMTP_TLS_KEY_FILE"`
	}

	// SignalsConfig configures delivery of async results and awakeable resolutions across
	// replicas through the database (#103). Used with DB_DRIVER=postgres.
	SignalsConfig struct {
		// PollInterval is how often a replica looks for signals for the workflows it runs.
		// A signal that lands on the replica running the workflow is delivered at once.
		PollInterval time.Duration `env:"SIGNALS_POLL_INTERVAL" envDefault:"1s"`
	}

	// ConcurrencyConfig configures the queue of workflows that wait for a slot (ADR-0084).
	ConcurrencyConfig struct {
		// PollInterval is how often a replica looks for slots freed by other replicas. A slot freed
		// on the same replica is given out at once.
		PollInterval time.Duration `env:"CONCURRENCY_POLL_INTERVAL" envDefault:"1s"`
	}

	// MetricsConfig configures the Prometheus endpoint.
	MetricsConfig struct {
		// EndpointEnabled serves /metrics, which needs no API key. Turn it off on a public
		// address when nothing scrapes it.
		EndpointEnabled bool `env:"METRICS_ENDPOINT_ENABLED" envDefault:"true"`
	}

	// MCPConfig configures the MCP server served at /mcp (#105).
	MCPConfig struct {
		// Enabled serves the MCP endpoint. It uses the same API keys as the HTTP API.
		Enabled bool `env:"MCP_ENABLED" envDefault:"true"`
	}

	// A2AConfig configures the Agent2Agent protocol (ADR-0063).
	A2AConfig struct {
		// Enabled serves the workflows whose schema publishes them as an agent, at
		// /a2a/{schemaID}. It uses the same API keys as the HTTP API.
		Enabled bool `env:"A2A_ENABLED" envDefault:"true"`
		// MaxWait is how long a message waits for the workflow to end before the caller gets the
		// task as it is. Keep it under the time after which a proxy in front cuts requests.
		MaxWait time.Duration `env:"A2A_MAX_WAIT" envDefault:"15s"`
		// AllowedPrivateNetworks is the comma separated list of non-public networks, in CIDR form,
		// where a2a nodes may call an agent. Empty means public addresses only.
		AllowedPrivateNetworks []netip.Prefix `env:"A2A_ALLOWED_PRIVATE_NETWORKS" envSeparator:","`
	}

	// APIAuthConfig configures API key authentication of the HTTP API (ADR-0034).
	APIAuthConfig struct {
		// Enabled requires a valid API key on every /v1 route except webhooks. Off by default
		// so local development needs no key; turn it on in every shared or public deployment.
		Enabled bool `env:"API_AUTH_ENABLED" envDefault:"false"`
		// AdminKey is an optional static key with the admin scope, read from the environment.
		// It bootstraps the first stored keys and is meant to be rotated out afterwards.
		// It must be at least 32 characters.
		AdminKey string `env:"API_AUTH_ADMIN_KEY"`
	}

	// PackageWorkersConfig configures calls to package workers, packages whose functions use the
	// "http" transport (ADR-0037).
	PackageWorkersConfig struct {
		// Timeout bounds one call to a worker.
		Timeout time.Duration `env:"PACKAGE_WORKERS_TIMEOUT" envDefault:"5m"`
		// Token is sent to workers as "Authorization: Bearer <token>".
		Token string `env:"PACKAGE_WORKERS_TOKEN"`
		// AllowedHosts, when set, is the comma separated list of hosts ("host" or "host:port") that
		// package endpoints may use. Registration and execution reject any other host.
		AllowedHosts []string `env:"PACKAGE_WORKERS_ALLOWED_HOSTS" envSeparator:","`
	}

	// WorkerTasksConfig configures the steps that workers take, those of functions with the "pull"
	// transport (ADR-0097).
	WorkerTasksConfig struct {
		// Lease is how long a worker has a step before it must say that it is still working, when it
		// does not ask for another time.
		Lease time.Duration `env:"WORKER_TASKS_LEASE" envDefault:"1m"`
		// MaxDeliveries is how many workers may take a step and stop before the result until it fails.
		MaxDeliveries int `env:"WORKER_TASKS_MAX_DELIVERIES" envDefault:"3"`
		// TakeTimeout is how long a step may wait for a worker until it fails.
		TakeTimeout time.Duration `env:"WORKER_TASKS_TAKE_TIMEOUT" envDefault:"24h"`
	}

	// CloudConfig configures the aws, gcp and azure packages and the queue triggers.
	CloudConfig struct {
		// AllowAmbientCredentials lets a node without credentials use the server's own cloud
		// identity (IAM role, Application Default Credentials, managed identity). Off by
		// default, since that identity belongs to the engine and every workflow author would
		// share it.
		AllowAmbientCredentials bool `env:"CLOUD_ALLOW_AMBIENT_CREDENTIALS" envDefault:"false"`
		// MaxObjectBytes caps one object read or written.
		MaxObjectBytes int64 `env:"CLOUD_MAX_OBJECT_BYTES" envDefault:"104857600"`
		// Timeout bounds one call to a provider.
		Timeout time.Duration `env:"CLOUD_TIMEOUT" envDefault:"2m"`
	}

	// SSHConfig configures the connections of the sftp and ssh packages (ADR-0043)
	// and what the ssh package may do (ADR-0044).
	SSHConfig struct {
		// AllowedPrivateNetworks is the comma separated list of non-public networks, in CIDR form,
		// that nodes may connect to. Empty means public addresses only.
		AllowedPrivateNetworks []netip.Prefix `env:"SSH_ALLOWED_PRIVATE_NETWORKS" envSeparator:","`
		// ExecAllowedHosts is the comma separated list of servers ("host" or "host:port") that
		// workflows may run commands on. "*" allows any. Empty turns remote commands off.
		ExecAllowedHosts []string `env:"SSH_EXEC_ALLOWED_HOSTS" envSeparator:","`
		// ExecMaxTimeout caps the time limit of one command.
		ExecMaxTimeout time.Duration `env:"SSH_EXEC_MAX_TIMEOUT" envDefault:"10m"`
		// ExecMaxOutputBytes caps what is kept of a command's stdout, and of its stderr.
		ExecMaxOutputBytes int `env:"SSH_EXEC_MAX_OUTPUT_BYTES" envDefault:"262144"`
	}

	// SecretsConfig configures the secret store backend (ADR-0031). Schemas
	// reference secrets by name; the engine resolves them per environment at
	// input-mapping time and redacts them from all sinks.
	SecretsConfig struct {
		// Driver selects the backend: "memory" (default, dev), "postgres" or "mysql" (both
		// encrypted at rest), or a read-only external manager: "vault", "infisical",
		// "aws-secrets-manager", "aws-parameter-store", "gcp-secret-manager" or "azure-key-vault".
		Driver string `env:"SECRETS_DRIVER" envDefault:"memory"`
		// EncryptionKey is a base64-encoded 32-byte AES-256 key; required for the
		// postgres and mysql drivers.
		EncryptionKey string `env:"SECRETS_ENCRYPTION_KEY"`
		// CacheTTL is how long a value read from an external manager is kept in memory (0 = never).
		CacheTTL time.Duration `env:"SECRETS_CACHE_TTL" envDefault:"30s"`
		// Prefix starts the name of every secret in an external manager, before the environment.
		Prefix    string `env:"SECRETS_PREFIX" envDefault:"fuse"`
		Vault     VaultSecretsConfig
		Infisical InfisicalSecretsConfig
		// GCPProject is the project of the gcp-secret-manager driver.
		GCPProject string `env:"SECRETS_GCP_PROJECT"`
		// AzureVaultURL is the address of the vault of the azure-key-vault driver.
		AzureVaultURL string `env:"SECRETS_AZURE_VAULT_URL"`
	}

	// VaultSecretsConfig locates the secrets in HashiCorp Vault or OpenBao. The address, namespace,
	// TLS settings and a fixed token come from the standard VAULT_* variables.
	VaultSecretsConfig struct {
		// Mount is the path of the KV version 2 engine.
		Mount string `env:"SECRETS_VAULT_MOUNT" envDefault:"secret"`
		// RoleID and SecretID sign in with AppRole.
		RoleID   string `env:"SECRETS_VAULT_ROLE_ID"`
		SecretID string `env:"SECRETS_VAULT_SECRET_ID"`
		// KubernetesRole signs in with the pod's service account.
		KubernetesRole string `env:"SECRETS_VAULT_KUBERNETES_ROLE"`
	}

	// InfisicalSecretsConfig locates the secrets in an Infisical project, read as a machine identity
	// with Universal Auth.
	InfisicalSecretsConfig struct {
		// SiteURL is the address of a self-hosted server. Empty means Infisical Cloud.
		SiteURL      string `env:"SECRETS_INFISICAL_SITE_URL"`
		ProjectID    string `env:"SECRETS_INFISICAL_PROJECT_ID"`
		ClientID     string `env:"SECRETS_INFISICAL_CLIENT_ID"`
		ClientSecret string `env:"SECRETS_INFISICAL_CLIENT_SECRET"`
		// Path is the folder of the secrets in every environment.
		Path string `env:"SECRETS_INFISICAL_PATH" envDefault:"/"`
		// Environments maps Fuse environments to Infisical slugs, as in "default:prod,staging:staging".
		Environments map[string]string `env:"SECRETS_INFISICAL_ENVIRONMENTS"`
	}

	// LLMConfig configures the available LLM provider connections. Each provider
	// is disabled by default; set the matching *_ENABLED var to turn it on.
	LLMConfig struct {
		// DefaultProvider is the registry key used when an agent/chat node omits a provider.
		DefaultProvider string            `env:"LLM_DEFAULT_PROVIDER" envDefault:"ollama"`
		OpenAI          LLMProviderConfig `envPrefix:"LLM_OPENAI_"`
		OpenRouter      LLMProviderConfig `envPrefix:"LLM_OPENROUTER_"`
		Ollama          LLMProviderConfig `envPrefix:"LLM_OLLAMA_"`
		Gemini          LLMProviderConfig `envPrefix:"LLM_GEMINI_"`
		Anthropic       LLMProviderConfig `envPrefix:"LLM_ANTHROPIC_"`
		// AnthropicPromptCache is how long Anthropic keeps the start of a prompt: "5m", "1h" or empty
		// for no cache.
		AnthropicPromptCache string `env:"LLM_ANTHROPIC_PROMPT_CACHE"`
		SpendLimit           LLMSpendLimitConfig
		// Prices lists what models cost in US dollars per million prompt and completion tokens, as
		// "provider/model=prompt:completion", for example "openai/gpt-4o=2.50:10".
		Prices []string `env:"LLM_PRICES" envSeparator:","`
	}

	// LLMSpendLimitConfig caps what AI nodes may spend, in US dollars (ADR-0058). 0 is no limit.
	// A workflow can set its own limits too, and every limit applies.
	LLMSpendLimitConfig struct {
		// RunUSD caps each run of every workflow.
		RunUSD float64 `env:"LLM_SPEND_LIMIT_RUN_USD" envDefault:"0"`
		// DayUSD and MonthUSD cap all workflows together, per day and calendar month in UTC.
		DayUSD   float64 `env:"LLM_SPEND_LIMIT_DAY_USD" envDefault:"0"`
		MonthUSD float64 `env:"LLM_SPEND_LIMIT_MONTH_USD" envDefault:"0"`
	}

	// LLMProviderConfig configures a single LLM provider connection.
	LLMProviderConfig struct {
		Enabled bool   `env:"ENABLED" envDefault:"false"`
		APIKey  string `env:"API_KEY"`
		BaseURL string `env:"BASE_URL"`
		Model   string `env:"MODEL"`
		// Credential references a credential id (ADR-0031); when set and API_KEY is not given, the
		// provider's apiKey is taken from that credential's apiKey field (resolved per environment).
		Credential  string  `env:"CREDENTIAL"`
		Temperature float32 `env:"TEMPERATURE" envDefault:"0.7"`
		// JSONSchemaOutput asks for structured answers through the provider's JSON output instead of
		// a forced tool call (ADR-0030). Its models must support it.
		JSONSchemaOutput bool `env:"JSON_SCHEMA_OUTPUT" envDefault:"false"`
	}

	// ParamsConfig configuration parameters
	ParamsConfig struct {
		LogLevel        string `env:"LOG_LEVEL"`
		LogFormat       string `env:"LOG_FORMAT" envDefault:"json"`
		ActorObserver   bool
		ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"30s"`
	}

	// ServerConfig http server config
	ServerConfig struct {
		// Host is the HTTP listen address. Empty (the default) listens on every interface,
		// IPv4 and IPv6; "0.0.0.0" is IPv4-only in Go and breaks platforms that reach the
		// app over IPv6, such as Laravel Cloud.
		Host string `env:"HOST"`
		Port string `env:"PORT" envDefault:"9090"`
		// BasePath is the URL path prefix the engine is reachable under when behind a
		// reverse proxy (e.g. "/fuse" for https://api.example.com/fuse). It is used to build
		// the Swagger UI redirect/spec URL so /docs works under the prefix. The proxy's
		// X-Forwarded-Prefix header takes precedence when present. Empty = served at root.
		BasePath string `env:"SERVER_BASE_PATH"`
		// PublicURL is the engine's URL as callers on the internet see it, base path included
		// (e.g. https://api.example.com/fuse). It cannot be guessed behind a proxy. Used to
		// register webhooks with providers such as Telegram; empty turns that off.
		PublicURL string `env:"PUBLIC_URL"`
	}

	// ClusterConfig configuration for ergo distributed clustering
	ClusterConfig struct {
		Enabled             bool   `env:"CLUSTER_ENABLED" envDefault:"false"`
		NodeName            string `env:"CLUSTER_NODE_NAME"`
		Cookie              string `env:"CLUSTER_COOKIE" envDefault:"fuse-cluster-secret"`
		AcceptorPort        uint16 `env:"CLUSTER_ACCEPTOR_PORT" envDefault:"15000"`
		HeadlessServiceFQDN string `env:"CLUSTER_HEADLESS_SERVICE_FQDN"`
		PeerNodesCSV        string `env:"CLUSTER_PEER_NODES"`
		// DiscoveryMode is how nodes find each other: static (CLUSTER_PEER_NODES), etcd, database, dns or redis (ADR-0065).
		DiscoveryMode string `env:"CLUSTER_DISCOVERY_MODE" envDefault:"static"`
		// AdvertiseHost is the address other nodes reach this one at (database and dns modes). Found by itself when empty.
		AdvertiseHost string `env:"CLUSTER_ADVERTISE_HOST,expand" envDefault:"${POD_IP}"`
		// DNSName has one A record per node (dns mode).
		DNSName string `env:"CLUSTER_DNS_NAME"`
		// RedisURL falls back to REDIS_URL, which managed platforms inject (redis mode).
		RedisURL     string `env:"CLUSTER_REDIS_URL,expand" envDefault:"${REDIS_URL}"`
		RedisChannel string `env:"CLUSTER_REDIS_CHANNEL" envDefault:"fuse:notices"`
		// EtcdEndpointsCSV is a comma-separated list of etcd client endpoints (e.g. http://etcd:2379).
		EtcdEndpointsCSV string `env:"CLUSTER_ETCD_ENDPOINTS"`
		EtcdCluster      string `env:"CLUSTER_ETCD_CLUSTER" envDefault:"default"`
		EtcdUsername     string `env:"CLUSTER_ETCD_USERNAME"`
		EtcdPassword     string `env:"CLUSTER_ETCD_PASSWORD"`
		// EtcdInsecureSkipVerify skips TLS certificate verification when connecting to etcd.
		EtcdInsecureSkipVerify bool `env:"CLUSTER_ETCD_TLS_INSECURE_SKIP_VERIFY" envDefault:"false"`
		// EtcdLeaseTTL is the etcd lease TTL in seconds for node registration (0 = registrar default).
		EtcdLeaseTTL int64 `env:"CLUSTER_ETCD_LEASE_TTL_SEC" envDefault:"0"`
	}

	// DatabaseConfig configuration for the persistence backend
	DatabaseConfig struct {
		Driver string `env:"DB_DRIVER" envDefault:"memory"`
		// PostgresDSN falls back to DATABASE_URL, the connection string managed
		// platforms (Laravel Cloud, Heroku, Render) inject when a Postgres resource
		// is attached, so the engine needs no duplicated DSN variable there.
		PostgresDSN string `env:"DB_POSTGRES_DSN,expand" envDefault:"${DATABASE_URL}"`
		// MySQLDSN is used when DB_DRIVER=mysql. It accepts a go-sql-driver DSN
		// (user:pass@tcp(host:3306)/db) or a mysql:// URL, and also falls back to DATABASE_URL.
		MySQLDSN        string        `env:"DB_MYSQL_DSN,expand" envDefault:"${DATABASE_URL}"`
		MaxOpenConns    int32         `env:"DB_MAX_OPEN_CONNS" envDefault:"25"`
		MaxIdleConns    int32         `env:"DB_MAX_IDLE_CONNS" envDefault:"25"`
		ConnMaxLifetime time.Duration `env:"DB_CONN_MAX_LIFETIME" envDefault:"5m"`
		// RowPayloadLimit is the size in bytes up to which the input or result of a step is kept in the
		// database row. Larger ones go to the object store (ADR-0102). 0 sends all of them there.
		RowPayloadLimit int `env:"DB_ROW_PAYLOAD_LIMIT" envDefault:"8192"`
		// WriteLanes is how many commits of running workflows one node makes at once. Writes that come
		// while all are busy share the next one (ADR-0103). 0 commits each write by itself.
		WriteLanes int `env:"DB_WRITE_LANES" envDefault:"8"`
	}

	// ObjectStoreConfig configuration for the pluggable object storage backend
	ObjectStoreConfig struct {
		Driver      string `env:"OBJECT_STORE_DRIVER" envDefault:"memory"`
		KeyPrefix   string `env:"OBJECT_STORE_KEY_PREFIX"`
		FSBasePath  string `env:"OBJECT_STORE_FS_BASE_PATH" envDefault:"./data/fuse"`
		S3Bucket    string `env:"OBJECT_STORE_S3_BUCKET"`
		S3Endpoint  string `env:"OBJECT_STORE_S3_ENDPOINT"`
		S3Region    string `env:"OBJECT_STORE_S3_REGION"`
		S3AccessKey string `env:"OBJECT_STORE_S3_ACCESS_KEY"`
		S3SecretKey string `env:"OBJECT_STORE_S3_SECRET_KEY"`
		S3UseSSL    bool   `env:"OBJECT_STORE_S3_USE_SSL" envDefault:"false"`
		// OrphanAge deletes payloads of executions that are not in the database once they are this
		// old (0 = never). It needs a database, and a bucket no other database uses.
		OrphanAge time.Duration `env:"OBJECT_STORE_ORPHAN_AGE" envDefault:"0"`
		// S3RejectHTML refuses to upload HTML files, which some providers delete or forbid.
		S3RejectHTML bool `env:"OBJECT_STORE_S3_REJECT_HTML" envDefault:"false"`
		// Platform holds the variables managed platforms inject when a bucket is attached.
		Platform PlatformBucketConfig
	}

	// PlatformBucketConfig is the bucket a managed platform (Laravel Cloud) attaches. The s3 driver
	// uses each value whose OBJECT_STORE_S3_* variable is unset, so nothing has to be copied.
	PlatformBucketConfig struct {
		Bucket    string `env:"AWS_BUCKET"`
		Endpoint  string `env:"AWS_ENDPOINT"`
		Region    string `env:"AWS_DEFAULT_REGION"`
		AccessKey string `env:"AWS_ACCESS_KEY_ID"`
		SecretKey string `env:"AWS_SECRET_ACCESS_KEY"`
		// SessionToken goes with temporary keys.
		SessionToken string `env:"AWS_SESSION_TOKEN"`
		// AWSRegion is what AWS sets in its containers. AWS_DEFAULT_REGION comes with an attached bucket and wins.
		AWSRegion string `env:"AWS_REGION"`
	}

	// IdempotencyConfig sets how long each kind of trigger remembers what it already started
	// (ADR-0017). 0 turns deduplication off for that kind.
	IdempotencyConfig struct {
		// TTL keeps the idempotencyKey of an HTTP trigger request.
		TTL time.Duration `env:"IDEMPOTENCY_TTL" envDefault:"24h"`
		// CronTTL keeps each minute a cron schedule fired in. It must outlast the clock difference
		// between replicas.
		CronTTL time.Duration `env:"IDEMPOTENCY_CRON_TTL" envDefault:"1h"`
		// EventTTL is how long an equal event from the same source starts nothing.
		EventTTL time.Duration `env:"IDEMPOTENCY_EVENT_TTL" envDefault:"10m"`
		// EmailTTL is how long a message that is sent again starts nothing.
		EmailTTL time.Duration `env:"IDEMPOTENCY_EMAIL_TTL" envDefault:"24h"`
	}

	// IdleConfig configures how the engine stops polling the database while it has no work, so a
	// database that scales to zero can sleep (ADR-0051). It needs HA_ENABLED and a single node.
	IdleConfig struct {
		// After is how long nothing must happen before the engine turns idle (0 = never).
		After time.Duration `env:"IDLE_AFTER" envDefault:"5m"`
		// CheckInterval is how often an idle engine still looks at the database (0 = never idle).
		CheckInterval time.Duration `env:"IDLE_CHECK_INTERVAL" envDefault:"1h"`
	}

	// RetentionConfig configures the deletion of ended executions (ADR-0056). It needs a database.
	RetentionConfig struct {
		// Period is how long a finished, failed or cancelled execution is kept (0 = forever).
		Period time.Duration `env:"EXECUTION_RETENTION" envDefault:"0"`
		// ArchiveAfter is how long the journal of an ended execution stays in the database before it moves to
		// the object store, where it can still be read (0 = until the execution is deleted, ADR-0117).
		ArchiveAfter time.Duration `env:"EXECUTION_ARCHIVE_AFTER" envDefault:"0"`
		// CleanupInterval is how often executions to archive or delete are looked for.
		CleanupInterval time.Duration `env:"EXECUTION_CLEANUP_INTERVAL" envDefault:"1h"`
		// Conversations is how long a conversation with an agent is kept after its last message
		// (0 = forever). It is separate because a conversation outlives its executions (ADR-0072).
		Conversations time.Duration `env:"CONVERSATION_RETENTION" envDefault:"0"`
		// Memories is how long an agent remembers a message about a person or thing (0 = forever). It
		// needs no use: each message goes when it is that old (ADR-0074).
		Memories time.Duration `env:"AGENT_MEMORY_RETENTION" envDefault:"0"`
	}

	// ReplayConfig configures batches of replays (ADR-0080).
	ReplayConfig struct {
		// Concurrency is how many replays of one batch run at a time, on all nodes together.
		Concurrency int `env:"REPLAY_CONCURRENCY" envDefault:"5"`
	}

	// HAConfig configuration for high availability mode
	HAConfig struct {
		Enabled            bool          `env:"HA_ENABLED" envDefault:"false"`
		NodeID             string        `env:"HA_NODE_ID"`
		HeartbeatInterval  time.Duration `env:"HA_HEARTBEAT_INTERVAL" envDefault:"10s"`
		ClaimSweepInterval time.Duration `env:"HA_CLAIM_SWEEP_INTERVAL" envDefault:"5s"`
		LeaseTimeout       time.Duration `env:"HA_LEASE_TIMEOUT" envDefault:"30s"`
	}

	// OtelConfig configures what is sent over OpenTelemetry (ADR-0020). The exporters also read
	// the standard OTEL_EXPORTER_OTLP_HEADERS, OTEL_RESOURCE_ATTRIBUTES and OTEL_TRACES_SAMPLER.
	OtelConfig struct {
		Enabled  bool   `env:"OTEL_ENABLED" envDefault:"false"`
		Endpoint string `env:"OTEL_EXPORTER_OTLP_ENDPOINT" envDefault:"localhost:4317"`
		// Protocol is "grpc" or "http/protobuf". With HTTP the endpoint is a URL.
		Protocol string `env:"OTEL_EXPORTER_OTLP_PROTOCOL" envDefault:"grpc"`
		// MetricsExporter "otlp" also sends the metrics of /metrics; "none" sends only traces.
		MetricsExporter string `env:"OTEL_METRICS_EXPORTER" envDefault:"none"`
		ServiceName     string `env:"OTEL_SERVICE_NAME" envDefault:"fuse"`
		ServiceVersion  string `env:"OTEL_SERVICE_VERSION" envDefault:"unknown"`
		Insecure        bool   `env:"OTEL_EXPORTER_OTLP_INSECURE" envDefault:"true"`
	}
)

// Instance initializes and parses the application configuration from environment variables. Returns the configuration or an error.
func Instance() *Config {
	if config != nil {
		return config
	}
	config = &Config{}
	if err := env.Parse(config); err != nil {
		panic(err)
	}
	return config
}

// EffectiveNodeID is the configured node ID, or the hostname when there is none. Every replica
// needs its own: two with the same ID both believe they own the same workflows.
func (h HAConfig) EffectiveNodeID() string {
	if h.NodeID != "" {
		return h.NodeID
	}
	hostname, _ := os.Hostname()
	return nodeIDFromHostname(hostname, processID())
}

// nodeIDFromHostname adds unique to a hostname that says nothing about the replica. Cloud Run, for
// one, calls every instance "localhost".
func nodeIDFromHostname(hostname, unique string) string {
	if hostname == "" || strings.EqualFold(hostname, "localhost") {
		return "node-" + unique
	}
	return hostname
}

// processID is random and stays the same while the process runs.
var processID = sync.OnceValue(uuid.NewString)

// Validate checks the fields of the Config object for correctness and returns an error if validation fails.
func (c *Config) Validate() error {
	if c.Cluster.Enabled {
		if err := c.validateCluster(); err != nil {
			return err
		}
	}
	if c.APIAuth.AdminKey != "" && len(c.APIAuth.AdminKey) < MinAdminKeyLength {
		return fmt.Errorf("API_AUTH_ADMIN_KEY must be at least %d characters", MinAdminKeyLength)
	}
	if age := c.ObjectStore.OrphanAge; age != 0 && age < MinOrphanAge {
		return fmt.Errorf("OBJECT_STORE_ORPHAN_AGE must be 0 or at least %s", MinOrphanAge)
	}
	switch c.LLM.AnthropicPromptCache {
	case "", "5m", "1h":
	default:
		return errors.New("LLM_ANTHROPIC_PROMPT_CACHE must be 5m, 1h or empty")
	}
	if c.Replay.Concurrency < 1 {
		return errors.New("REPLAY_CONCURRENCY must be at least 1")
	}
	if c.WorkerTasks.Lease <= 0 || c.WorkerTasks.MaxDeliveries < 1 || c.WorkerTasks.TakeTimeout <= 0 {
		return errors.New("WORKER_TASKS_LEASE, WORKER_TASKS_MAX_DELIVERIES and WORKER_TASKS_TAKE_TIMEOUT must be positive")
	}
	return c.Retention.validate()
}

// MinOrphanAge is the shortest OBJECT_STORE_ORPHAN_AGE. A payload is written before its row.
const MinOrphanAge = 24 * time.Hour

// MinExecutionRetention is the shortest EXECUTION_RETENTION. An execution that has just ended is
// still being written, and a queue may deliver its message again.
const MinExecutionRetention = time.Hour

func (r RetentionConfig) validate() error {
	if r.Period == 0 && r.ArchiveAfter == 0 && r.Conversations == 0 && r.Memories == 0 {
		return nil
	}
	if r.Period != 0 && r.Period < MinExecutionRetention {
		return fmt.Errorf("EXECUTION_RETENTION must be 0 or at least %s", MinExecutionRetention)
	}
	if r.ArchiveAfter != 0 && r.ArchiveAfter < MinExecutionRetention {
		return fmt.Errorf("EXECUTION_ARCHIVE_AFTER must be 0 or at least %s", MinExecutionRetention)
	}
	if r.Period != 0 && r.ArchiveAfter >= r.Period {
		return errors.New("EXECUTION_ARCHIVE_AFTER must be shorter than EXECUTION_RETENTION")
	}
	if r.Conversations != 0 && r.Conversations < MinExecutionRetention {
		return fmt.Errorf("CONVERSATION_RETENTION must be 0 or at least %s", MinExecutionRetention)
	}
	if r.Memories != 0 && r.Memories < MinExecutionRetention {
		return fmt.Errorf("AGENT_MEMORY_RETENTION must be 0 or at least %s", MinExecutionRetention)
	}
	if r.CleanupInterval < time.Minute {
		return errors.New("EXECUTION_CLEANUP_INTERVAL must be at least 1m")
	}
	return nil
}

func (c *Config) validateCluster() error {
	mode := c.Cluster.DiscoveryModeNormalized()
	missing := func(name string) error {
		return fmt.Errorf("%s is required when CLUSTER_ENABLED=true and CLUSTER_DISCOVERY_MODE=%s", name, mode)
	}
	switch mode {
	case ClusterDiscoveryModeStatic:
	case ClusterDiscoveryModeEtcd:
		if len(c.Cluster.EtcdEndpointsList()) == 0 {
			return missing("CLUSTER_ETCD_ENDPOINTS")
		}
	case ClusterDiscoveryModeDatabase:
		if !c.HA.Enabled {
			return missing("HA_ENABLED=true")
		}
	case ClusterDiscoveryModeDNS:
		if c.Cluster.DNSName == "" {
			return missing("CLUSTER_DNS_NAME")
		}
	case ClusterDiscoveryModeRedis:
		if c.Cluster.RedisURL == "" {
			return missing("CLUSTER_REDIS_URL")
		}
	default:
		return fmt.Errorf("CLUSTER_DISCOVERY_MODE must be static, etcd, database, dns or redis, not %q", mode)
	}
	// The default cookie is public. Static and etcd keep accepting it so an upgrade does not stop them.
	if c.Cluster.FindsNodesByAddress() && c.Cluster.Cookie == defaultClusterCookie {
		return missing("CLUSTER_COOKIE (a secret shared by the nodes)")
	}
	return nil
}

// ConnectsNodes reports whether nodes open connections to each other.
func (c *ClusterConfig) ConnectsNodes() bool {
	return c.Enabled && c.DiscoveryModeNormalized() != ClusterDiscoveryModeRedis
}

// FindsNodesByAddress reports whether a node is known by its address alone, not by a given name.
func (c *ClusterConfig) FindsNodesByAddress() bool {
	mode := c.DiscoveryModeNormalized()
	return c.Enabled && (mode == ClusterDiscoveryModeDatabase || mode == ClusterDiscoveryModeDNS)
}

// DiscoveryModeNormalized returns the discovery mode in lower case (default static).
func (c *ClusterConfig) DiscoveryModeNormalized() string {
	s := strings.ToLower(strings.TrimSpace(c.DiscoveryMode))
	if s == "" {
		return ClusterDiscoveryModeStatic
	}
	return s
}

// EtcdEndpointsList returns CLUSTER_ETCD_ENDPOINTS as trimmed non-empty entries.
func (c *ClusterConfig) EtcdEndpointsList() []string {
	if c.EtcdEndpointsCSV == "" {
		return nil
	}
	parts := strings.Split(c.EtcdEndpointsCSV, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// PeerNodeNames returns CLUSTER_PEER_NODES split into non-empty trimmed entries (full ergo node names).
func (c *ClusterConfig) PeerNodeNames() []string {
	if c.PeerNodesCSV == "" {
		return nil
	}
	parts := strings.Split(c.PeerNodesCSV, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
