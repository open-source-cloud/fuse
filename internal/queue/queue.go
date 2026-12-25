// Package queue consumes messages from queues and topics (SQS, Pub/Sub, Service Bus, Kafka,
// RabbitMQ, NATS JetStream) for the queue trigger (ADR-0041). A Consumer pulls messages, runs a Handler for each one
// with bounded concurrency, and acks a message only when its Handler returns nil.
package queue

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Drivers
const (
	DriverSQS        = "sqs"
	DriverPubSub     = "pubsub"
	DriverServiceBus = "servicebus"
	DriverKafka      = "kafka"
	DriverRabbitMQ   = "rabbitmq"
	DriverNATS       = "nats"
)

// DefaultConcurrency is the number of messages handled at once when a trigger sets none.
const DefaultConcurrency = 4

// ErrUnknownDriver is returned for a driver this package does not support.
var ErrUnknownDriver = errors.New("unknown queue driver")

// ErrCredentialsRequired is returned when a trigger has no credential and the server does not
// let triggers use its own cloud identity.
var ErrCredentialsRequired = errors.New("queue trigger needs a credential " +
	"(using the server's own cloud identity is off, see CLOUD_ALLOW_AMBIENT_CREDENTIALS)")

// ErrAmbientHost is returned when a trigger without a credential points at a host that is not
// the provider's own, which would send the server's identity token there.
var ErrAmbientHost = errors.New("a queue trigger without a credential must use the provider's own host")

// sqsSuffixes are the SQS queue URL domains of the AWS partitions.
var sqsSuffixes = []string{".amazonaws.com", ".amazonaws.com.cn"}

// bareHost matches a plain DNS name: labels of letters, digits and hyphens, with no port,
// path, query, fragment or user info that a client could read as a different host.
var bareHost = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// serviceBusSuffixes are the Service Bus namespace domains of the Azure clouds.
var serviceBusSuffixes = []string{
	".servicebus.windows.net", ".servicebus.chinacloudapi.cn", ".servicebus.usgovcloudapi.net",
}

// Message is one message from a queue or subscription.
type Message struct {
	ID            string
	Body          []byte
	Attributes    map[string]string
	PublishedAt   time.Time
	DeliveryCount int
}

// Handler processes one message. nil acks it; an error leaves it for redelivery.
type Handler func(ctx context.Context, msg Message) error

// Consumer pulls messages until its context is cancelled.
type Consumer interface {
	// Run blocks, calling h for each message, until ctx is done or the source fails.
	Run(ctx context.Context, h Handler) error
	// Close releases the client.
	Close() error
}

// Config selects and configures a driver. Credentials holds the fields of the trigger's
// credential; a driver falls back to its SDK's default credential chain when they are empty.
type Config struct {
	Driver       string
	Queue        string
	Subscription string
	Project      string
	Region       string
	Namespace    string
	Endpoint     string
	Concurrency  int
	Credentials  map[string]string
	// AllowAmbientCredentials lets a trigger without Credentials use the SDK default chain,
	// which is the server's own identity (CLOUD_ALLOW_AMBIENT_CREDENTIALS).
	AllowAmbientCredentials bool
	// Logf reports errors that cannot be returned, such as a failed ack or nack.
	Logf func(format string, args ...any)
}

func (c Config) logf() func(format string, args ...any) {
	if c.Logf != nil {
		return c.Logf
	}
	return func(string, ...any) {}
}

// CredentialFields lists the credential fields each driver reads.
var CredentialFields = map[string][]string{
	DriverSQS:        {"accessKeyId", "secretAccessKey", "sessionToken"},
	DriverPubSub:     {"serviceAccountJson"},
	DriverServiceBus: {"connectionString"},
	DriverKafka:      {"username", "password", "mechanism"},
	DriverRabbitMQ:   {"username", "password"},
	DriverNATS:       {"username", "password", "token", "creds"},
}

// New builds the Consumer for cfg.Driver.
func New(ctx context.Context, cfg Config) (Consumer, error) {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = DefaultConcurrency
	}
	if _, known := CredentialFields[cfg.Driver]; !known {
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, cfg.Driver)
	}
	if err := checkAmbient(cfg); err != nil {
		return nil, err
	}
	switch cfg.Driver {
	case DriverSQS:
		return newSQS(ctx, cfg)
	case DriverPubSub:
		return newPubSub(ctx, cfg)
	case DriverServiceBus:
		return newServiceBus(cfg)
	case DriverKafka:
		return newKafka(cfg)
	case DriverRabbitMQ:
		return newRabbitMQ(cfg)
	case DriverNATS:
		return newNATS(cfg)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, cfg.Driver)
	}
}

func hasCredentials(cfg Config) bool {
	for _, field := range CredentialFields[cfg.Driver] {
		if cfg.Credentials[field] != "" {
			return true
		}
	}
	return false
}

// checkAmbient decides whether a trigger may run without its own credential. Without one, the
// SDK uses the server's identity, so that needs AllowAmbientCredentials and every host the
// trigger names must be the provider's own: a custom endpoint or namespace would receive the
// server's token. A Pub/Sub trigger may also run without one against the emulator the server
// points at with PUBSUB_EMULATOR_HOST.
//
// Kafka, RabbitMQ and NATS have no identity of the server to fall back to, so they need no check.
func checkAmbient(cfg Config) error {
	if hasCredentials(cfg) || slices.Contains([]string{DriverKafka, DriverRabbitMQ, DriverNATS}, cfg.Driver) {
		return nil
	}
	if cfg.Driver == DriverPubSub && os.Getenv("PUBSUB_EMULATOR_HOST") != "" && cfg.Endpoint == "" {
		return nil
	}
	if !cfg.AllowAmbientCredentials {
		return ErrCredentialsRequired
	}
	if cfg.Endpoint != "" {
		return fmt.Errorf("%w: endpoint %q needs a credential", ErrAmbientHost, cfg.Endpoint)
	}
	switch cfg.Driver {
	case DriverSQS:
		u, err := url.Parse(cfg.Queue)
		if err != nil || u.Scheme != "https" || !hasAnySuffix(strings.ToLower(u.Hostname()), sqsSuffixes) {
			return fmt.Errorf("%w: queue %q is not an amazonaws.com URL", ErrAmbientHost, cfg.Queue)
		}
	case DriverServiceBus:
		ns := strings.ToLower(cfg.Namespace)
		if !bareHost.MatchString(ns) || !hasAnySuffix(ns, serviceBusSuffixes) {
			return fmt.Errorf("%w: namespace %q is not a Service Bus domain", ErrAmbientHost, cfg.Namespace)
		}
	}
	return nil
}

func hasAnySuffix(s string, suffixes []string) bool {
	for _, suffix := range suffixes {
		if strings.HasSuffix(s, suffix) {
			return true
		}
	}
	return false
}

// settleTimeout bounds an ack or nack call after the handler returns, even when the
// consumer's context is already cancelled.
const settleTimeout = 10 * time.Second

func settleContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), settleTimeout)
}
