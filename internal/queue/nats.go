package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// natsRedeliveryPause is how long the server waits before it delivers a failed message again.
const natsRedeliveryPause = 5 * time.Second

// natsConsumer reads a durable consumer (Subscription) of a JetStream stream (Queue). Both must
// exist.
type natsConsumer struct {
	cfg  Config
	opts []nats.Option
}

func newNATS(cfg Config) (*natsConsumer, error) {
	if err := requireFields(DriverNATS, map[string]string{
		"endpoint": cfg.Endpoint, "queue": cfg.Queue, "subscription": cfg.Subscription,
	}); err != nil {
		return nil, err
	}
	for server := range strings.SplitSeq(cfg.Endpoint, ",") {
		if err := rejectUserInfo(strings.TrimSpace(server)); err != nil {
			return nil, fmt.Errorf("nats: %w", err)
		}
	}
	opts := []nats.Option{nats.Name("fuse"), nats.Timeout(connectTimeout)}
	if user := cfg.Credentials["username"]; user != "" {
		opts = append(opts, nats.UserInfo(user, cfg.Credentials["password"]))
	}
	if token := cfg.Credentials["token"]; token != "" {
		opts = append(opts, nats.Token(token))
	}
	if creds := cfg.Credentials["creds"]; creds != "" {
		opts = append(opts, nats.UserCredentialBytes([]byte(creds)))
	}
	return &natsConsumer{cfg: cfg, opts: opts}, nil
}

func (c *natsConsumer) Run(ctx context.Context, h Handler) error {
	conn, err := nats.Connect(c.cfg.Endpoint, c.opts...)
	if err != nil {
		return fmt.Errorf("nats: connect: %w", err)
	}
	defer conn.Close()
	messages, err := c.messages(ctx, conn)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer messages.Stop()
	defer context.AfterFunc(ctx, messages.Stop)()

	workers := newLimiter(c.cfg.Concurrency)
	defer func() {
		workers.wait()
		_ = conn.FlushTimeout(settleTimeout) // sends the last acks
	}()
	for {
		m, err := messages.Next()
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, jetstream.ErrNoHeartbeat) {
			continue // the client asks again by itself
		}
		if err != nil {
			return fmt.Errorf("nats: receive: %w", err)
		}
		workers.run(func() { c.handle(ctx, h, m) })
	}
}

func (c *natsConsumer) messages(ctx context.Context, conn *nats.Conn) (jetstream.MessagesContext, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("nats: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	consumer, err := js.Consumer(ctx, c.cfg.Queue, c.cfg.Subscription)
	if err != nil {
		return nil, fmt.Errorf("nats: consumer %s of stream %s: %w", c.cfg.Subscription, c.cfg.Queue, err)
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(c.cfg.Concurrency))
	if err != nil {
		return nil, fmt.Errorf("nats: consume: %w", err)
	}
	return messages, nil
}

func (c *natsConsumer) handle(ctx context.Context, h Handler, m jetstream.Msg) {
	msg, err := natsMessage(m)
	if err == nil {
		err = h(ctx, msg)
	}
	if err != nil {
		c.cfg.logf()("nats: message %s failed: %v", msg.ID, err)
		err = m.NakWithDelay(natsRedeliveryPause)
	} else {
		err = m.Ack()
	}
	if err != nil {
		c.cfg.logf()("nats: settle message %s (it will be redelivered): %v", msg.ID, err)
	}
}

// natsMessage builds the id from the position and the time, because the positions of a stream start
// again when it is deleted and created with the same name.
func natsMessage(m jetstream.Msg) (Message, error) {
	meta, err := m.Metadata()
	if err != nil {
		return Message{}, err
	}
	attributes := make(map[string]string, len(m.Headers())+1)
	attributes["nats_subject"] = m.Subject()
	for name, values := range m.Headers() {
		attributes[name] = strings.Join(values, ",")
	}
	return Message{
		ID:            fmt.Sprintf("%s/%d/%d", meta.Stream, meta.Sequence.Stream, meta.Timestamp.UnixNano()),
		Body:          m.Data(),
		Attributes:    attributes,
		PublishedAt:   meta.Timestamp.UTC(),
		DeliveryCount: int(meta.NumDelivered), //nolint:gosec // a small counter
	}, nil
}

func (c *natsConsumer) Close() error { return nil }
