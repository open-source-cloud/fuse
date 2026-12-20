// Package queue consumes messages from cloud queues and topics (SQS, Pub/Sub, Service Bus)
// for the queue trigger (ADR-0041). A Consumer pulls messages, runs a Handler for each one
// with bounded concurrency, and acks a message only when its Handler returns nil.
package queue

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Drivers
const (
	DriverSQS        = "sqs"
	DriverPubSub     = "pubsub"
	DriverServiceBus = "servicebus"
)

// DefaultConcurrency is the number of messages handled at once when a trigger sets none.
const DefaultConcurrency = 4

// ErrUnknownDriver is returned for a driver this package does not support.
var ErrUnknownDriver = errors.New("unknown queue driver")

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
}

// New builds the Consumer for cfg.Driver.
func New(ctx context.Context, cfg Config) (Consumer, error) {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = DefaultConcurrency
	}
	switch cfg.Driver {
	case DriverSQS:
		return newSQS(ctx, cfg)
	case DriverPubSub:
		return newPubSub(ctx, cfg)
	case DriverServiceBus:
		return newServiceBus(cfg)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownDriver, cfg.Driver)
	}
}

// settleTimeout bounds an ack or nack call after the handler returns, even when the
// consumer's context is already cancelled.
const settleTimeout = 10 * time.Second

func settleContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), settleTimeout)
}
