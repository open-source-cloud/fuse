package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
)

// sbReceiver is the part of the Service Bus receiver the consumer uses.
type sbReceiver interface {
	ReceiveMessages(ctx context.Context, maxMessages int, options *azservicebus.ReceiveMessagesOptions) ([]*azservicebus.ReceivedMessage, error)
	CompleteMessage(ctx context.Context, message *azservicebus.ReceivedMessage, options *azservicebus.CompleteMessageOptions) error
	AbandonMessage(ctx context.Context, message *azservicebus.ReceivedMessage, options *azservicebus.AbandonMessageOptions) error
	Close(ctx context.Context) error
}

type serviceBusConsumer struct {
	client      *azservicebus.Client
	receiver    sbReceiver
	concurrency int
	logf        func(format string, args ...any)
}

func newServiceBus(cfg Config) (*serviceBusConsumer, error) {
	if cfg.Queue == "" {
		return nil, errors.New("servicebus: queue (or topic, with subscription) is required")
	}
	var client *azservicebus.Client
	var err error
	if cs := cfg.Credentials["connectionString"]; cs != "" {
		client, err = azservicebus.NewClientFromConnectionString(cs, nil)
	} else {
		if cfg.Namespace == "" {
			return nil, errors.New("servicebus: a connectionString credential or a namespace is required")
		}
		cred, credErr := azidentity.NewDefaultAzureCredential(nil)
		if credErr != nil {
			return nil, fmt.Errorf("servicebus: default credential: %w", credErr)
		}
		client, err = azservicebus.NewClient(cfg.Namespace, cred, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("servicebus: new client: %w", err)
	}
	var receiver *azservicebus.Receiver
	if cfg.Subscription != "" {
		receiver, err = client.NewReceiverForSubscription(cfg.Queue, cfg.Subscription, nil)
	} else {
		receiver, err = client.NewReceiverForQueue(cfg.Queue, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("servicebus: new receiver: %w", err)
	}
	c := newServiceBusConsumer(receiver, cfg.Concurrency)
	c.logf = cfg.logf()
	c.client = client
	return c, nil
}

func newServiceBusConsumer(receiver sbReceiver, concurrency int) *serviceBusConsumer {
	return &serviceBusConsumer{receiver: receiver, concurrency: concurrency, logf: Config{}.logf()}
}

func (c *serviceBusConsumer) Run(ctx context.Context, h Handler) error {
	sem := make(chan struct{}, c.concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		msgs, err := c.receiver.ReceiveMessages(ctx, c.concurrency, nil)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("servicebus: receive: %w", err)
		}
		for _, m := range msgs {
			sem <- struct{}{}
			wg.Add(1)
			go func(m *azservicebus.ReceivedMessage) {
				defer func() { <-sem; wg.Done() }()
				c.handle(ctx, h, m)
			}(m)
		}
	}
	return nil
}

func (c *serviceBusConsumer) handle(ctx context.Context, h Handler, m *azservicebus.ReceivedMessage) {
	msg := Message{ID: m.MessageID, Body: m.Body, Attributes: map[string]string{}, DeliveryCount: int(m.DeliveryCount)}
	for k, v := range m.ApplicationProperties {
		msg.Attributes[k] = fmt.Sprint(v)
	}
	if m.EnqueuedTime != nil {
		msg.PublishedAt = m.EnqueuedTime.UTC()
	}
	err := h(ctx, msg)
	sctx, cancel := settleContext()
	defer cancel()
	if err == nil {
		if cErr := c.receiver.CompleteMessage(sctx, m, nil); cErr != nil {
			c.logf("servicebus: complete message %s (it will be redelivered): %v", msg.ID, cErr)
		}
		return
	}
	if aErr := c.receiver.AbandonMessage(sctx, m, nil); aErr != nil {
		c.logf("servicebus: abandon message %s after %v: %v", msg.ID, err, aErr)
	}
}

func (c *serviceBusConsumer) Close() error {
	ctx, cancel := settleContext()
	defer cancel()
	err := c.receiver.Close(ctx)
	if c.client != nil {
		err = errors.Join(err, c.client.Close(ctx))
	}
	return err
}
