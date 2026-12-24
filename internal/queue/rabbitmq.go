package queue

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
)

// rabbitConsumer reads one RabbitMQ queue, which must exist.
type rabbitConsumer struct{ cfg Config }

func newRabbitMQ(cfg Config) (*rabbitConsumer, error) {
	if err := requireFields(DriverRabbitMQ, map[string]string{"endpoint": cfg.Endpoint, "queue": cfg.Queue}); err != nil {
		return nil, err
	}
	if err := rejectUserInfo(cfg.Endpoint); err != nil {
		return nil, fmt.Errorf("rabbitmq: %w", err)
	}
	if _, err := amqp.ParseURI(cfg.Endpoint); err != nil {
		return nil, fmt.Errorf("rabbitmq: endpoint: %w", err)
	}
	return &rabbitConsumer{cfg: cfg}, nil
}

func (c *rabbitConsumer) Run(ctx context.Context, h Handler) error {
	settings := amqp.Config{Dial: amqp.DefaultDial(connectTimeout), Properties: amqp.NewConnectionProperties()}
	settings.Properties.SetClientConnectionName("fuse")
	if user := c.cfg.Credentials["username"]; user != "" {
		settings.SASL = []amqp.Authentication{&amqp.PlainAuth{Username: user, Password: c.cfg.Credentials["password"]}}
	}
	conn, err := amqp.DialConfig(c.cfg.Endpoint, settings)
	if err != nil {
		return fmt.Errorf("rabbitmq: connect: %w", err)
	}
	defer func() { _ = conn.Close() }()
	channel, err := conn.Channel()
	if err != nil {
		return fmt.Errorf("rabbitmq: open channel: %w", err)
	}
	closed := channel.NotifyClose(make(chan *amqp.Error, 1))
	if err := channel.Qos(c.cfg.Concurrency, 0, false); err != nil {
		return fmt.Errorf("rabbitmq: set prefetch: %w", err)
	}
	deliveries, err := channel.Consume(c.cfg.Queue, "", false, false, false, false, nil)
	if err != nil {
		return fmt.Errorf("rabbitmq: consume: %w", err)
	}

	// A closed channel also ends the work on its messages, which the broker delivers again.
	ctx, cancel := context.WithCancel(ctx)
	workers := newLimiter(c.cfg.Concurrency)
	defer workers.wait()
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-deliveries:
			if !ok {
				if reason := <-closed; reason != nil {
					return fmt.Errorf("rabbitmq: connection closed: %w", reason)
				}
				return fmt.Errorf("rabbitmq: the server cancelled the consumer of queue %s", c.cfg.Queue)
			}
			workers.run(func() { c.handle(ctx, h, d) })
		}
	}
}

// handle keeps a message that fails and tries it again. RabbitMQ would hand back a message that is
// returned at once, and one without an id would come back as a new message.
func (c *rabbitConsumer) handle(ctx context.Context, h Handler, d amqp.Delivery) {
	msg := rabbitMessage(d)
	if err := handleUntilDone(ctx, h, msg, c.cfg.logf()); err != nil {
		return // not acked: it goes back to the queue when the connection closes
	}
	if err := d.Ack(false); err != nil {
		c.cfg.logf()("rabbitmq: ack message %s (it will be redelivered): %v", msg.ID, err)
	}
}

func rabbitMessage(d amqp.Delivery) Message {
	id := d.MessageId
	if id == "" {
		// A hash of the body would drop a second message with the same content.
		id = uuid.NewString()
	}
	attributes := make(map[string]string, len(d.Headers)+1)
	attributes["amqp_routing_key"] = d.RoutingKey
	for name, value := range d.Headers {
		attributes[name] = fmt.Sprint(value)
	}
	msg := Message{ID: id, Body: d.Body, Attributes: attributes, DeliveryCount: 1}
	if !d.Timestamp.IsZero() {
		msg.PublishedAt = d.Timestamp.UTC()
	}
	// Only quorum queues count the deliveries.
	if n, ok := d.Headers["x-delivery-count"].(int64); ok {
		msg.DeliveryCount = int(n) + 1
	} else if d.Redelivered {
		msg.DeliveryCount = 2
	}
	return msg
}

func (c *rabbitConsumer) Close() error { return nil }
