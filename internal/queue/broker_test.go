package queue_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/open-source-cloud/fuse/internal/queue"
)

// startConsumer runs a consumer in the background. The returned function stops it and waits.
func startConsumer(t *testing.T, cfg queue.Config, h queue.Handler) (stop func()) {
	t.Helper()
	cfg.Logf = t.Logf
	consumer, err := queue.New(t.Context(), cfg)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumer.Run(ctx, h) }()
	return sync.OnceFunc(func() {
		cancel()
		assert.NoError(t, <-done)
		assert.NoError(t, consumer.Close())
	})
}

// failOnce refuses the first attempt at every message and passes on the second.
func failOnce(out chan<- queue.Message) queue.Handler {
	var seen sync.Map
	return func(_ context.Context, m queue.Message) error {
		if _, again := seen.LoadOrStore(m.ID, true); !again {
			return errors.New("not yet")
		}
		out <- m
		return nil
	}
}

func receive(t *testing.T, in <-chan queue.Message) queue.Message {
	t.Helper()
	select {
	case m := <-in:
		return m
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for a message")
		return queue.Message{}
	}
}

func assertNothing(t *testing.T, in <-chan queue.Message, wait time.Duration) {
	t.Helper()
	select {
	case m := <-in:
		t.Fatalf("message %s came again", m.ID)
	case <-time.After(wait):
	}
}

// brokerAddress skips the test when the variable with the address of a test broker is not set.
func brokerAddress(t *testing.T, variable string) string {
	t.Helper()
	address := os.Getenv(variable)
	if address == "" {
		t.Skip(variable + " is not set")
	}
	return address
}

func TestKafka_FakeBroker(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	testKafka(t, strings.Join(cluster.ListenAddrs(), ","))
}

func TestKafka_RealBroker(t *testing.T) { testKafka(t, brokerAddress(t, "FUSE_TEST_KAFKA")) }

func testKafka(t *testing.T, address string) {
	client, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(address, ",")...))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	topic := "orders-" + uuid.NewString()
	admin := kadm.NewClient(client)
	_, err = admin.CreateTopic(t.Context(), 1, 1, nil, topic)
	require.NoError(t, err)
	produce := func(body string) {
		require.NoError(t, client.ProduceSync(t.Context(), &kgo.Record{
			Topic: topic, Key: []byte("k"), Value: []byte(body),
			Headers: []kgo.RecordHeader{{Key: "source", Value: []byte("shop")}},
		}).FirstErr())
	}
	cfg := queue.Config{Driver: queue.DriverKafka, Endpoint: address, Queue: topic, Subscription: "fuse"}
	committed := func() int64 {
		offsets, err := admin.FetchOffsets(t.Context(), "fuse")
		if err != nil {
			return -1
		}
		at, ok := offsets.Lookup(topic, 0)
		if !ok {
			return -1
		}
		return at.At
	}

	produce("before the trigger")
	got := make(chan queue.Message, 10)
	stop := startConsumer(t, cfg, failOnce(got))
	t.Cleanup(stop)
	require.Eventually(t, func() bool { return committed() == 1 }, 20*time.Second, 50*time.Millisecond, "the group starts at the end")

	produce("first")
	m := receive(t, got)
	assert.Equal(t, "first", string(m.Body), "older messages are left alone")
	assert.Equal(t, map[string]string{"kafka_key": "k", "source": "shop"}, m.Attributes)
	assert.True(t, strings.HasPrefix(m.ID, topic+"/0/1/"), m.ID)
	assert.WithinDuration(t, time.Now(), m.PublishedAt, time.Minute)
	require.Eventually(t, func() bool { return committed() == 2 }, 20*time.Second, 50*time.Millisecond)
	stop()

	produce("while stopped")
	stop = startConsumer(t, cfg, failOnce(got))
	t.Cleanup(stop)
	assert.Equal(t, "while stopped", string(receive(t, got).Body))
	assertNothing(t, got, 500*time.Millisecond)
}

func TestKafka_KeepsAMessageThatFails(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
	require.NoError(t, err)
	t.Cleanup(cluster.Close)
	address := strings.Join(cluster.ListenAddrs(), ",")
	client, err := kgo.NewClient(kgo.SeedBrokers(address))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	cfg := queue.Config{Driver: queue.DriverKafka, Endpoint: address, Queue: "orders", Subscription: "fuse"}

	tried := make(chan queue.Message, 10)
	stop := startConsumer(t, cfg, func(_ context.Context, m queue.Message) error {
		tried <- m
		return errors.New("no")
	})
	admin := kadm.NewClient(client)
	require.Eventually(t, func() bool {
		offsets, err := admin.FetchOffsets(t.Context(), "fuse")
		_, ok := offsets.Lookup("orders", 0)
		return err == nil && ok
	}, 10*time.Second, 20*time.Millisecond)
	require.NoError(t, client.ProduceSync(t.Context(), &kgo.Record{Topic: "orders", Value: []byte("x")}).FirstErr())
	first := receive(t, tried)
	stop()

	got := make(chan queue.Message, 10)
	stop = startConsumer(t, cfg, func(_ context.Context, m queue.Message) error { got <- m; return nil })
	t.Cleanup(stop)
	assert.Equal(t, first.ID, receive(t, got).ID)
}

func TestRabbitMQ_RealBroker(t *testing.T) {
	address := brokerAddress(t, "FUSE_TEST_RABBITMQ")
	conn, err := amqp.Dial(address)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	channel, err := conn.Channel()
	require.NoError(t, err)
	name := "orders-" + uuid.NewString()
	_, err = channel.QueueDeclare(name, true, false, false, false, amqp.Table{"x-queue-type": "quorum"})
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = channel.QueueDelete(name, false, false, false) })
	publish := func(id, body string) {
		require.NoError(t, channel.PublishWithContext(t.Context(), "", name, false, false, amqp.Publishing{
			MessageId: id, Body: []byte(body), Headers: amqp.Table{"source": "shop"}, Timestamp: time.Now(),
		}))
	}
	cfg := queue.Config{Driver: queue.DriverRabbitMQ, Queue: name}
	cfg.Endpoint, cfg.Credentials = splitCredentials(t, address)

	got := make(chan queue.Message, 10)
	stop := startConsumer(t, cfg, failOnce(got))
	publish("m-1", "first")
	m := receive(t, got)
	assert.Equal(t, "m-1", m.ID)
	assert.Equal(t, "first", string(m.Body))
	assert.Equal(t, map[string]string{"amqp_routing_key": name, "source": "shop"}, m.Attributes)
	publish("", "same")
	publish("", "same")
	assert.NotEqual(t, receive(t, got).ID, receive(t, got).ID, "two messages without an id are two messages")
	stop()

	tried := make(chan queue.Message, 10)
	stop = startConsumer(t, cfg, func(_ context.Context, m queue.Message) error {
		tried <- m
		return errors.New("no")
	})
	publish("m-2", "kept")
	assert.Equal(t, 1, receive(t, tried).DeliveryCount, "acked messages do not come back")
	stop()

	stop = startConsumer(t, cfg, func(_ context.Context, m queue.Message) error { got <- m; return nil })
	t.Cleanup(stop)
	m = receive(t, got)
	assert.Equal(t, "m-2", m.ID)
	assert.Equal(t, 2, m.DeliveryCount)
}

func TestRabbitMQ_MissingQueue(t *testing.T) {
	cfg := queue.Config{Driver: queue.DriverRabbitMQ, Queue: "none-" + uuid.NewString()}
	cfg.Endpoint, cfg.Credentials = splitCredentials(t, brokerAddress(t, "FUSE_TEST_RABBITMQ"))
	consumer, err := queue.New(t.Context(), cfg)
	require.NoError(t, err)

	err = consumer.Run(t.Context(), nil)

	assert.ErrorContains(t, err, "NOT_FOUND")
}

func TestNATS_RealBroker(t *testing.T) {
	address := brokerAddress(t, "FUSE_TEST_NATS")
	conn, err := nats.Connect(address)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	name := "orders-" + uuid.NewString()
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = js.DeleteStream(context.Background(), name) })
	_, err = stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: "fuse", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	publish := func(body string) {
		_, err := js.PublishMsg(t.Context(), &nats.Msg{Subject: name + ".new", Data: []byte(body), Header: nats.Header{"Source": {"shop"}}})
		require.NoError(t, err)
	}
	cfg := queue.Config{Driver: queue.DriverNATS, Queue: name, Subscription: "fuse"}
	cfg.Endpoint, cfg.Credentials = splitCredentials(t, address)

	got := make(chan queue.Message, 10)
	stop := startConsumer(t, cfg, failOnce(got))
	publish("first")
	m := receive(t, got)
	assert.Equal(t, "first", string(m.Body))
	assert.Equal(t, 2, m.DeliveryCount)
	assert.Equal(t, map[string]string{"nats_subject": name + ".new", "Source": "shop"}, m.Attributes)
	assert.True(t, strings.HasPrefix(m.ID, name+"/1/"), m.ID)
	stop()

	publish("while stopped")
	stop = startConsumer(t, cfg, func(_ context.Context, m queue.Message) error { got <- m; return nil })
	t.Cleanup(stop)
	assert.Equal(t, "while stopped", string(receive(t, got).Body))
	assertNothing(t, got, 500*time.Millisecond)
}

func splitCredentials(t *testing.T, address string) (string, map[string]string) {
	t.Helper()
	u, err := url.Parse(address)
	require.NoError(t, err)
	password, _ := u.User.Password()
	credentials := map[string]string{"username": u.User.Username(), "password": password}
	u.User = nil
	return u.String(), credentials
}

func TestNew_BrokerSettings(t *testing.T) {
	kafka := queue.Config{Driver: queue.DriverKafka, Endpoint: "tls://a:9093,b:9093", Queue: "orders", Subscription: "fuse"}
	with := func(cfg queue.Config, change func(*queue.Config)) queue.Config { change(&cfg); return cfg }
	tests := []struct {
		name    string
		cfg     queue.Config
		wantErr string
	}{
		{name: "kafka", cfg: kafka},
		{name: "kafka with SCRAM", cfg: with(kafka, func(c *queue.Config) {
			c.Credentials = map[string]string{"username": "u", "password": "p", "mechanism": "scram-sha-512"}
		})},
		{name: "kafka with an unknown mechanism", cfg: with(kafka, func(c *queue.Config) {
			c.Credentials = map[string]string{"username": "u", "mechanism": "GSSAPI"}
		}), wantErr: "GSSAPI"},
		{name: "kafka without a group", cfg: with(kafka, func(c *queue.Config) { c.Subscription = "" }), wantErr: "subscription is required"},
		{name: "kafka with a password in the endpoint", cfg: with(kafka, func(c *queue.Config) { c.Endpoint = "u:p@a:9092" }), wantErr: "host1:9092"},
		{name: "rabbitmq", cfg: queue.Config{Driver: queue.DriverRabbitMQ, Endpoint: "amqps://a/vhost", Queue: "orders"}},
		{name: "rabbitmq without an endpoint", cfg: queue.Config{Driver: queue.DriverRabbitMQ, Queue: "orders"}, wantErr: "endpoint is required"},
		{name: "rabbitmq with a password in the endpoint", cfg: queue.Config{Driver: queue.DriverRabbitMQ, Endpoint: "amqp://u:p@a", Queue: "orders"}, wantErr: "credential"},
		{name: "nats", cfg: queue.Config{Driver: queue.DriverNATS, Endpoint: "nats://a:4222,nats://b:4222", Queue: "ORDERS", Subscription: "fuse"}},
		{name: "nats with a password in the endpoint", cfg: queue.Config{Driver: queue.DriverNATS, Endpoint: "nats://a,nats://u:p@b", Queue: "ORDERS", Subscription: "fuse"}, wantErr: "credential"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			consumer, err := queue.New(t.Context(), tt.cfg)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.NoError(t, consumer.Close())
		})
	}
}
