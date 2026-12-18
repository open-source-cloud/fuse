package queue

import (
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/pubsub/v2"
	"google.golang.org/api/option"
)

type pubsubConsumer struct {
	client       *pubsub.Client
	subscription string
	concurrency  int
}

func newPubSub(ctx context.Context, cfg Config) (*pubsubConsumer, error) {
	if cfg.Project == "" || cfg.Subscription == "" {
		return nil, errors.New("pubsub: project and subscription are required")
	}
	var opts []option.ClientOption
	if js := cfg.Credentials["serviceAccountJson"]; js != "" {
		opts = append(opts, option.WithAuthCredentialsJSON(option.ServiceAccount, []byte(js)))
	}
	if cfg.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(cfg.Endpoint))
	}
	client, err := pubsub.NewClient(ctx, cfg.Project, opts...)
	if err != nil {
		return nil, fmt.Errorf("pubsub: new client: %w", err)
	}
	return newPubSubConsumer(client, cfg.Subscription, cfg.Concurrency), nil
}

func newPubSubConsumer(client *pubsub.Client, subscription string, concurrency int) *pubsubConsumer {
	return &pubsubConsumer{client: client, subscription: subscription, concurrency: concurrency}
}

func (c *pubsubConsumer) Run(ctx context.Context, h Handler) error {
	sub := c.client.Subscriber(c.subscription)
	sub.ReceiveSettings.MaxOutstandingMessages = c.concurrency
	err := sub.Receive(ctx, func(ctx context.Context, m *pubsub.Message) {
		msg := Message{ID: m.ID, Body: m.Data, Attributes: m.Attributes, PublishedAt: m.PublishTime.UTC()}
		if m.DeliveryAttempt != nil {
			msg.DeliveryCount = *m.DeliveryAttempt
		}
		if h(ctx, msg) == nil {
			m.Ack()
			return
		}
		m.Nack()
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("pubsub: receive: %w", err)
	}
	return nil
}

func (c *pubsubConsumer) Close() error { return c.client.Close() }
