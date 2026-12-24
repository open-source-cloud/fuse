package queue_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/pubsub/v2"
	pb "cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// collector records handled messages and fails the ones whose body is "fail".
type collector struct {
	mu   sync.Mutex
	msgs []queue.Message
	done chan struct{}
	want int
}

func newCollector(want int) *collector { return &collector{done: make(chan struct{}), want: want} }

func (c *collector) handle(_ context.Context, m queue.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, m)
	if len(c.msgs) == c.want {
		close(c.done)
	}
	if string(m.Body) == "fail" {
		return errors.New("handler failed")
	}
	return nil
}

func runUntil(t *testing.T, c queue.Consumer, col *collector) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- c.Run(ctx, col.handle) }()
	select {
	case <-col.done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for messages")
	}
	cancel()
	require.NoError(t, <-errCh)
}

type fakeSQS struct {
	mu        sync.Mutex
	pending   []types.Message
	deleted   []string
	requeued  []string
	visibilty []int32
	settleErr error
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	n := min(int(in.MaxNumberOfMessages), len(f.pending))
	out := f.pending[:n]
	f.pending = f.pending[n:]
	f.mu.Unlock()
	if n == 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return &sqs.ReceiveMessageOutput{Messages: out}, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	return &sqs.DeleteMessageOutput{}, f.settleErr
}

func (f *fakeSQS) ChangeMessageVisibility(_ context.Context, in *sqs.ChangeMessageVisibilityInput, _ ...func(*sqs.Options)) (*sqs.ChangeMessageVisibilityOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requeued = append(f.requeued, aws.ToString(in.ReceiptHandle))
	f.visibilty = append(f.visibilty, in.VisibilityTimeout)
	return &sqs.ChangeMessageVisibilityOutput{}, f.settleErr
}

func sqsMsg(id, body string) types.Message {
	return types.Message{
		MessageId: aws.String(id), ReceiptHandle: aws.String("rh-" + id), Body: aws.String(body),
		Attributes: map[string]string{"ApproximateReceiveCount": "2", "SentTimestamp": "1766016000000"},
		MessageAttributes: map[string]types.MessageAttributeValue{
			"tenant": {DataType: aws.String("String"), StringValue: aws.String("acme")},
		},
	}
}

func TestSQSConsumer_AcksSuccessAndRequeuesFailure(t *testing.T) {
	api := &fakeSQS{pending: []types.Message{sqsMsg("m1", `{"id":1}`), sqsMsg("m2", "fail")}}
	col := newCollector(2)

	runUntil(t, queue.NewSQSConsumerForTest(api, "https://sqs.local/q", 2), col)

	assert.Equal(t, []string{"rh-m1"}, api.deleted)
	assert.Equal(t, []string{"rh-m2"}, api.requeued)
	assert.Equal(t, []int32{1}, api.visibilty)
	var m1 queue.Message
	for _, m := range col.msgs {
		if m.ID == "m1" {
			m1 = m
		}
	}
	assert.JSONEq(t, `{"id":1}`, string(m1.Body))
	assert.Equal(t, "acme", m1.Attributes["tenant"])
	assert.Equal(t, 2, m1.DeliveryCount)
	assert.Equal(t, time.UnixMilli(1766016000000).UTC(), m1.PublishedAt)
}

func TestSQSConsumer_LogsSettleErrors(t *testing.T) {
	api := &fakeSQS{pending: []types.Message{sqsMsg("m1", "ok"), sqsMsg("m2", "fail")}, settleErr: errors.New("access denied")}
	var mu sync.Mutex
	var logged []string
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}

	runUntil(t, queue.NewSQSConsumerWithLogForTest(api, logf), newCollector(2))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, logged, 2)
	assert.Contains(t, strings.Join(logged, "\n"), "delete message m1")
	assert.Contains(t, strings.Join(logged, "\n"), "release message m2")
}

type fakeServiceBus struct {
	mu        sync.Mutex
	pending   []*azservicebus.ReceivedMessage
	completed []string
	abandoned []string
}

func (f *fakeServiceBus) ReceiveMessages(ctx context.Context, maxMessages int, _ *azservicebus.ReceiveMessagesOptions) ([]*azservicebus.ReceivedMessage, error) {
	f.mu.Lock()
	n := min(maxMessages, len(f.pending))
	out := f.pending[:n]
	f.pending = f.pending[n:]
	f.mu.Unlock()
	if n == 0 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return out, nil
}

func (f *fakeServiceBus) CompleteMessage(_ context.Context, m *azservicebus.ReceivedMessage, _ *azservicebus.CompleteMessageOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, m.MessageID)
	return nil
}

func (f *fakeServiceBus) AbandonMessage(_ context.Context, m *azservicebus.ReceivedMessage, _ *azservicebus.AbandonMessageOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.abandoned = append(f.abandoned, m.MessageID)
	return nil
}

func (f *fakeServiceBus) Close(context.Context) error { return nil }

func TestServiceBusConsumer_CompletesSuccessAndAbandonsFailure(t *testing.T) {
	enq := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	api := &fakeServiceBus{pending: []*azservicebus.ReceivedMessage{
		{MessageID: "a", Body: []byte("ok"), DeliveryCount: 1, EnqueuedTime: &enq, ApplicationProperties: map[string]any{"n": 3}},
		{MessageID: "b", Body: []byte("fail")},
	}}
	col := newCollector(2)

	runUntil(t, queue.NewServiceBusConsumerForTest(api, 4), col)

	assert.Equal(t, []string{"a"}, api.completed)
	assert.Equal(t, []string{"b"}, api.abandoned)
	for _, m := range col.msgs {
		if m.ID == "a" {
			assert.Equal(t, "3", m.Attributes["n"])
			assert.Equal(t, enq, m.PublishedAt)
			assert.Equal(t, 1, m.DeliveryCount)
		}
	}
}

func TestPubSubConsumer_AcksSuccessAndNacksFailure(t *testing.T) {
	ctx := context.Background()
	srv := pstest.NewServer()
	t.Cleanup(func() { _ = srv.Close() })
	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client, err := pubsub.NewClient(ctx, "proj", option.WithGRPCConn(conn))
	require.NoError(t, err)

	topic := "projects/proj/topics/orders"
	_, err = client.TopicAdminClient.CreateTopic(ctx, &pb.Topic{Name: topic})
	require.NoError(t, err)
	_, err = client.SubscriptionAdminClient.CreateSubscription(ctx, &pb.Subscription{
		Name: "projects/proj/subscriptions/orders-fuse", Topic: topic, AckDeadlineSeconds: 10,
	})
	require.NoError(t, err)
	okID := srv.Publish(topic, []byte(`{"order":7}`), map[string]string{"source": "shop"})
	srv.Publish(topic, []byte("fail"), nil)

	// The failed message is nacked and redelivered, so wait for at least three deliveries.
	col := newCollector(3)
	runUntil(t, queue.NewPubSubConsumerForTest(client, "orders-fuse", 2), col)

	var acked bool
	for _, m := range srv.Messages() {
		if m.ID == okID {
			acked = m.Acks > 0
		}
	}
	assert.True(t, acked, "successful message must be acked")
	var redelivered int
	for _, m := range col.msgs {
		if string(m.Body) == "fail" {
			redelivered++
		}
		if m.ID == okID {
			assert.Equal(t, "shop", m.Attributes["source"])
		}
	}
	assert.GreaterOrEqual(t, redelivered, 2, "nacked message must come back")
}

func TestNew_UnknownDriver(t *testing.T) {
	_, err := queue.New(context.Background(), queue.Config{Driver: "other"})
	require.ErrorIs(t, err, queue.ErrUnknownDriver)
}

func TestNew_RequiredFields(t *testing.T) {
	creds := map[string]map[string]string{
		queue.DriverSQS:        {"accessKeyId": "x", "secretAccessKey": "y"},
		queue.DriverPubSub:     {"serviceAccountJson": "{}"},
		queue.DriverServiceBus: {"connectionString": "x"},
	}
	for d, c := range creds {
		t.Run(d, func(t *testing.T) {
			_, err := queue.New(context.Background(), queue.Config{Driver: d, Credentials: c})
			require.Error(t, err)
			assert.NotErrorIs(t, err, queue.ErrCredentialsRequired, "the driver's own field check must fail")
		})
	}
}
