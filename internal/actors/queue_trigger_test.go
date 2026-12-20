package actors

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/queue"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWorkflows struct {
	mu  sync.Mutex
	ids map[string]bool
}

func (f *fakeWorkflows) Exists(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ids[id]
}

func (f *fakeWorkflows) add(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids[id] = true
}

type sentTriggers struct {
	mu   sync.Mutex
	msgs []messaging.TriggerWorkflowMessage
}

func (s *sentTriggers) all() []messaging.TriggerWorkflowMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]messaging.TriggerWorkflowMessage(nil), s.msgs...)
}

// newTestQueueManager returns a manager whose sends "create" the workflow unless create is false.
func newTestQueueManager(t *testing.T, create bool) (*queueManager, *fakeWorkflows, *sentTriggers) {
	t.Helper()
	wfs := &fakeWorkflows{ids: map[string]bool{}}
	sent := &sentTriggers{}
	m := newQueueManager(queueManagerDeps{
		workflows:  wfs,
		defaultEnv: "default",
	})
	m.createTimeout = 200 * time.Millisecond
	m.pollEvery = 5 * time.Millisecond
	m.send = func(msg messaging.Message) error {
		trig, err := msg.TriggerWorkflowMessage()
		if err != nil {
			return err
		}
		sent.mu.Lock()
		sent.msgs = append(sent.msgs, trig)
		sent.mu.Unlock()
		if create {
			wfs.add(trig.WorkflowID.String())
		}
		return nil
	}
	return m, wfs, sent
}

var testQueueRoute = queueRoute{schemaID: "orders", cfg: internalworkflow.QueueConfig{Driver: queue.DriverSQS, Queue: "q", Environment: "production"}}

func TestQueueManagerHandler_StartsWorkflowWithMessageInput(t *testing.T) {
	m, _, sent := newTestQueueManager(t, true)
	h := m.handler(testQueueRoute, "production")
	published := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	err := h(context.Background(), queue.Message{
		ID: "m1", Body: []byte(`{"orderId":42}`), Attributes: map[string]string{"tenant": "acme"},
		PublishedAt: published, DeliveryCount: 1,
	})

	require.NoError(t, err)
	msgs := sent.all()
	require.Len(t, msgs, 1)
	assert.Equal(t, "orders", msgs[0].SchemaID)
	assert.Equal(t, "production", msgs[0].Environment)
	assert.Equal(t, map[string]any{"orderId": float64(42)}, msgs[0].Input["body"])
	assert.Equal(t, map[string]any{"tenant": "acme"}, msgs[0].Input["attributes"])
	assert.Equal(t, "m1", msgs[0].Input["messageId"])
	assert.Equal(t, "2026-12-18T12:00:00Z", msgs[0].Input["publishedAt"])
	assert.Equal(t, "sqs", msgs[0].Input["driver"])
}

func TestQueueManagerHandler_TextBodyStaysText(t *testing.T) {
	m, _, sent := newTestQueueManager(t, true)

	require.NoError(t, m.handler(testQueueRoute, "default")(context.Background(), queue.Message{ID: "t", Body: []byte("hello")}))

	assert.Equal(t, "hello", sent.all()[0].Input["body"])
}

func TestQueueManagerHandler_RedeliveryDoesNotStartTwice(t *testing.T) {
	m, _, sent := newTestQueueManager(t, true)
	h := m.handler(testQueueRoute, "default")
	msg := queue.Message{ID: "m1", Body: []byte("x")}

	require.NoError(t, h(context.Background(), msg))
	require.NoError(t, h(context.Background(), msg))

	assert.Len(t, sent.all(), 1)
}

func TestQueueManagerHandler_NacksUntilWorkflowIsSavedAndReusesID(t *testing.T) {
	m, wfs, sent := newTestQueueManager(t, false)
	h := m.handler(testQueueRoute, "default")
	msg := queue.Message{ID: "m1", Body: []byte("x")}

	require.Error(t, h(context.Background(), msg), "not saved yet: leave the message on the queue")

	first := sent.all()[0].WorkflowID
	wfs.add(first.String())
	require.NoError(t, h(context.Background(), msg))
	assert.Len(t, sent.all(), 1, "already saved: ack without a second trigger")
}

func TestQueueManagerHandler_RedeliveryWhileTriggerPendingDoesNotResend(t *testing.T) {
	m, _, sent := newTestQueueManager(t, false)
	h := m.handler(testQueueRoute, "default")
	msg := queue.Message{ID: "m1", Body: []byte("x")}

	require.Error(t, h(context.Background(), msg))
	require.Error(t, h(context.Background(), msg), "trigger still queued in the supervisor")

	assert.Len(t, sent.all(), 1)
}

func TestQueueManagerHandler_ResendsAfterPendingTTLKeepingWorkflowID(t *testing.T) {
	m, _, sent := newTestQueueManager(t, false)
	m.pendingTTL = 0
	h := m.handler(testQueueRoute, "default")
	msg := queue.Message{ID: "m1", Body: []byte("x")}

	require.Error(t, h(context.Background(), msg))
	require.Error(t, h(context.Background(), msg))

	msgs := sent.all()
	require.Len(t, msgs, 2)
	assert.Equal(t, msgs[0].WorkflowID, msgs[1].WorkflowID)
}

func TestQueueManagerHandler_FailedSendClearsPending(t *testing.T) {
	m, _, _ := newTestQueueManager(t, true)
	calls := 0
	m.send = func(messaging.Message) error {
		calls++
		return errors.New("supervisor down")
	}
	h := m.handler(testQueueRoute, "default")
	msg := queue.Message{ID: "m1", Body: []byte("x")}

	require.Error(t, h(context.Background(), msg))
	require.Error(t, h(context.Background(), msg))

	assert.Equal(t, 2, calls)
}

func TestQueueWorkflowID_SameOnEveryReplica(t *testing.T) {
	msg := queue.Message{ID: "m1", Body: []byte("x")}
	replicaA, _, sentA := newTestQueueManager(t, true)
	replicaB, _, sentB := newTestQueueManager(t, true)

	require.NoError(t, replicaA.handler(testQueueRoute, "default")(context.Background(), msg))
	require.NoError(t, replicaB.handler(testQueueRoute, "default")(context.Background(), msg))

	assert.Equal(t, sentA.all()[0].WorkflowID, sentB.all()[0].WorkflowID)
	assert.NotEqual(t, queueWorkflowID("orders", msg), queueWorkflowID("other", msg))
	assert.NotEqual(t, queueWorkflowID("orders", msg), queueWorkflowID("orders", queue.Message{ID: "m2"}))
}

type fakeConsumer struct {
	cfg    queue.Config
	closed chan struct{}
}

func (c *fakeConsumer) Run(ctx context.Context, _ queue.Handler) error {
	<-ctx.Done()
	return nil
}

func (c *fakeConsumer) Close() error {
	close(c.closed)
	return nil
}

func TestQueueManagerSync_StartsChangesAndStopsConsumers(t *testing.T) {
	m, _, _ := newTestQueueManager(t, true)
	var mu sync.Mutex
	consumers := map[string]*fakeConsumer{}
	m.newConsumer = func(_ context.Context, cfg queue.Config) (queue.Consumer, error) {
		mu.Lock()
		defer mu.Unlock()
		c := &fakeConsumer{cfg: cfg, closed: make(chan struct{})}
		consumers[cfg.Queue] = c
		return c, nil
	}
	routes := []queueRoute{
		{schemaID: "a", cfg: internalworkflow.QueueConfig{Driver: queue.DriverSQS, Queue: "qa"}},
		{schemaID: "b", cfg: internalworkflow.QueueConfig{Driver: queue.DriverSQS, Queue: "qb"}},
	}
	m.listRoutes = func() ([]queueRoute, error) { return routes, nil }

	require.NoError(t, m.sync())
	assert.Equal(t, 2, m.size())

	routes = []queueRoute{{schemaID: "a", cfg: internalworkflow.QueueConfig{Driver: queue.DriverSQS, Queue: "qa2"}}}
	require.NoError(t, m.sync())

	assert.Equal(t, 1, m.size())
	for _, q := range []string{"qa", "qb"} {
		select {
		case <-consumers[q].closed:
		default:
			t.Fatalf("consumer %s should be closed", q)
		}
	}
	require.Contains(t, consumers, "qa2")

	m.stopAll()
	<-consumers["qa2"].closed
	assert.Equal(t, 0, m.size())
}

func TestQueueManagerCredentials_ReadsDriverFields(t *testing.T) {
	store := secrets.NewMemorySecretStore()
	ctx := context.Background()
	scope := secrets.Scope{Environment: "production"}
	require.NoError(t, store.Set(ctx, scope, secrets.CredentialSecretName("aws", "accessKeyId"), "AKIA"))
	require.NoError(t, store.Set(ctx, scope, secrets.CredentialSecretName("aws", "secretAccessKey"), "shh"))
	m := newQueueManager(queueManagerDeps{secrets: store})
	r := queueRoute{schemaID: "s", cfg: internalworkflow.QueueConfig{Driver: queue.DriverSQS, Credential: "aws"}}

	creds, err := m.credentials(r, "production")

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"accessKeyId": "AKIA", "secretAccessKey": "shh"}, creds)

	_, err = m.credentials(r, "staging")
	require.Error(t, err, "a credential with no fields in this environment is a configuration error")
}

func TestQueueManagerStart_ConsumerErrorIsReported(t *testing.T) {
	m, _, _ := newTestQueueManager(t, true)
	m.newConsumer = func(context.Context, queue.Config) (queue.Consumer, error) { return nil, errors.New("bad config") }

	err := m.start(testQueueRoute)

	require.Error(t, err)
	assert.Equal(t, 0, m.size())
}
