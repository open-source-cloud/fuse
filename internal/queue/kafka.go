package queue

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

// kafkaTLSScheme in front of the endpoint turns TLS on.
const kafkaTLSScheme = "tls://"

// kafkaConsumer reads one topic (Queue) in a consumer group (Subscription). Kafka has no ack per
// message: it records how far the group has read in each partition. So the consumer takes a small
// batch, waits until every message in it is handled and then commits.
type kafkaConsumer struct {
	cfg     Config
	connect []kgo.Opt
}

func newKafka(cfg Config) (*kafkaConsumer, error) {
	if err := requireFields(DriverKafka, map[string]string{
		"endpoint": cfg.Endpoint, "queue": cfg.Queue, "subscription": cfg.Subscription,
	}); err != nil {
		return nil, err
	}
	brokers, useTLS := strings.CutPrefix(cfg.Endpoint, kafkaTLSScheme)
	if strings.ContainsAny(brokers, "@/") {
		return nil, errors.New("kafka: the endpoint is a list such as host1:9092,host2:9092, with tls:// in front to use TLS")
	}
	connect := []kgo.Opt{kgo.SeedBrokers(strings.Split(brokers, ",")...)}
	if useTLS {
		connect = append(connect, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}))
	}
	if cfg.Credentials["username"] != "" {
		mechanism, err := kafkaSASL(cfg.Credentials)
		if err != nil {
			return nil, err
		}
		connect = append(connect, kgo.SASL(mechanism))
	}
	return &kafkaConsumer{cfg: cfg, connect: connect}, nil
}

func kafkaSASL(credentials map[string]string) (sasl.Mechanism, error) {
	user, password := credentials["username"], credentials["password"]
	switch name := strings.ToUpper(credentials["mechanism"]); name {
	case "", "PLAIN":
		return plain.Auth{User: user, Pass: password}.AsMechanism(), nil
	case "SCRAM-SHA-256":
		return scram.Auth{User: user, Pass: password}.AsSha256Mechanism(), nil
	case "SCRAM-SHA-512":
		return scram.Auth{User: user, Pass: password}.AsSha512Mechanism(), nil
	default:
		return nil, fmt.Errorf("kafka: mechanism %q is not PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512", name)
	}
}

func (c *kafkaConsumer) Run(ctx context.Context, h Handler) error {
	if err := c.startAtEnd(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("kafka: %w", err)
	}
	client, err := kgo.NewClient(append(slices.Clone(c.connect),
		kgo.ConsumerGroup(c.cfg.Subscription),
		kgo.ConsumeTopics(c.cfg.Queue),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	)...)
	if err != nil {
		return fmt.Errorf("kafka: new client: %w", err)
	}
	defer client.CloseAllowingRebalance()
	for ctx.Err() == nil {
		fetches := client.PollRecords(ctx, c.cfg.Concurrency)
		if ctx.Err() != nil {
			return nil
		}
		c.handleBatch(ctx, client, h, fetches.Records())
		client.AllowRebalance()
		if errs := fetches.Errors(); len(errs) > 0 {
			return fmt.Errorf("kafka: receive: %w", errs[0].Err)
		}
	}
	return nil
}

func (c *kafkaConsumer) handleBatch(ctx context.Context, client *kgo.Client, h Handler, records []*kgo.Record) {
	if len(records) == 0 {
		return
	}
	workers := newLimiter(c.cfg.Concurrency)
	for _, record := range records {
		workers.run(func() { _ = handleUntilDone(ctx, h, kafkaMessage(record), c.cfg.logf()) })
	}
	workers.wait()
	if ctx.Err() != nil {
		// Some may not be done, so the whole batch comes again. The ones that are done are dropped
		// by their message id.
		return
	}
	settle, cancel := settleContext()
	defer cancel()
	if err := client.CommitRecords(settle, records...); err != nil {
		c.cfg.logf()("kafka: commit (the messages will be redelivered): %v", err)
	}
}

// startAtEnd makes a new group begin with the messages that arrive from now on, instead of starting
// a workflow for everything the topic still holds. It records the position before consuming, so
// messages that arrive while the engine is down are not skipped.
func (c *kafkaConsumer) startAtEnd(ctx context.Context) error {
	client, err := kgo.NewClient(c.connect...)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	admin := kadm.NewClient(client)
	committed, err := admin.FetchOffsetsForTopics(ctx, c.cfg.Subscription, c.cfg.Queue)
	if err != nil {
		return fmt.Errorf("read the position of group %s: %w", c.cfg.Subscription, err)
	}
	ends, err := admin.ListEndOffsets(ctx, c.cfg.Queue)
	if err != nil {
		return fmt.Errorf("read the end of topic %s: %w", c.cfg.Queue, err)
	}
	if err := ends.Error(); err != nil {
		return fmt.Errorf("read the end of topic %s: %w", c.cfg.Queue, err)
	}
	missing := kadm.Offsets{}
	ends.Each(func(end kadm.ListedOffset) {
		if at, ok := committed.Lookup(end.Topic, end.Partition); !ok || at.At < 0 {
			missing.AddOffset(end.Topic, end.Partition, end.Offset, end.LeaderEpoch)
		}
	})
	if len(missing) == 0 {
		return nil
	}
	err = admin.CommitAllOffsets(ctx, c.cfg.Subscription, missing)
	if errors.Is(err, kerr.UnknownMemberID) || errors.Is(err, kerr.RebalanceInProgress) || errors.Is(err, kerr.IllegalGeneration) {
		return nil // the group is already running on another replica, which did this
	}
	if err != nil {
		return fmt.Errorf("set the position of group %s: %w", c.cfg.Subscription, err)
	}
	return nil
}

// kafkaMessage builds the id from the position and the time, because the positions of a topic start
// again when it is deleted and created with the same name.
func kafkaMessage(r *kgo.Record) Message {
	attributes := make(map[string]string, len(r.Headers)+1)
	if len(r.Key) > 0 {
		attributes["kafka_key"] = string(r.Key)
	}
	for _, header := range r.Headers {
		attributes[header.Key] = string(header.Value)
	}
	return Message{
		ID:          fmt.Sprintf("%s/%d/%d/%d", r.Topic, r.Partition, r.Offset, r.Timestamp.UnixMilli()),
		Body:        r.Value,
		Attributes:  attributes,
		PublishedAt: r.Timestamp.UTC(),
	}
}

func (c *kafkaConsumer) Close() error { return nil }
