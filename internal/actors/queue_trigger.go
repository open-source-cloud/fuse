package actors

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	queueResyncInterval   = 30 * time.Second
	queuePendingTTL       = 10 * time.Minute
	queueCreateTimeout    = 30 * time.Second
	queueRestartBackoff   = 5 * time.Second
	queueMaxRestartPeriod = time.Minute
)

type queueResync struct{}

// QueueTriggerFactory is a factory for creating QueueTrigger actors
type QueueTriggerFactory ActorFactory[*QueueTrigger]

// NewQueueTriggerFactory creates a new QueueTriggerFactory
func NewQueueTriggerFactory(
	cfg *config.Config,
	graphService services.GraphService,
	secretStore secrets.SecretStore,
	workflowRepo repositories.WorkflowRepository,
) *QueueTriggerFactory {
	return &QueueTriggerFactory{
		Factory: func() gen.ProcessBehavior {
			return &QueueTrigger{manager: newQueueManager(queueManagerDeps{
				graphService: graphService,
				secrets:      secretStore,
				workflows:    workflowRepo,
				defaultEnv:   cfg.Environment,
			})}
		},
	}
}

// QueueTrigger runs one consumer per schema with a queue trigger (ADR-0041) and keeps
// the set in step with the saved schemas.
type QueueTrigger struct {
	act.Actor
	manager *queueManager
}

// Init starts the consumers for the schemas saved so far
func (a *QueueTrigger) Init(_ ...any) error {
	a.manager.send = func(msg messaging.Message) error {
		return a.Node().Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
	}
	a.manager.logf = func(format string, args ...any) { a.Log().Warning(format, args...) }
	if err := a.manager.sync(); err != nil {
		a.Log().Error("queue trigger: failed to load schemas: %s", err)
	}
	a.scheduleResync()
	a.Log().Info("queue trigger started with %d consumers", a.manager.size())
	return nil
}

func (a *QueueTrigger) scheduleResync() {
	if _, err := a.SendAfter(a.PID(), queueResync{}, queueResyncInterval); err != nil {
		a.Log().Warning("queue trigger: failed to schedule resync: %s", err)
	}
}

// HandleMessage starts and stops consumers when schemas change
func (a *QueueTrigger) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(queueResync); ok {
		if err := a.manager.sync(); err != nil {
			a.Log().Warning("queue trigger: failed to resync: %s", err)
		}
		a.scheduleResync()
	}
	return nil
}

// Terminate stops all consumers
func (a *QueueTrigger) Terminate(reason error) {
	a.manager.stopAll()
	a.Log().Info("queue trigger terminated: %s", reason)
}

type queueRoute struct {
	schemaID string
	cfg      internalworkflow.QueueConfig
}

func (r queueRoute) signature() string {
	b, _ := json.Marshal(r.cfg)
	return r.schemaID + ":" + string(b)
}

type runningConsumer struct {
	signature string
	cancel    context.CancelFunc
	done      chan struct{}
}

type queueManagerDeps struct {
	graphService services.GraphService
	secrets      secrets.SecretStore
	workflows    workflowExister
	defaultEnv   string
}

// workflowExister is the part of the workflow repository the manager needs.
type workflowExister interface {
	Exists(id string) bool
}

// queueManager owns the consumers. It is plain Go so it can be tested without ergo.
type queueManager struct {
	queueManagerDeps
	listRoutes    func() ([]queueRoute, error)
	newConsumer   func(context.Context, queue.Config) (queue.Consumer, error)
	send          func(messaging.Message) error
	logf          func(format string, args ...any)
	createTimeout time.Duration
	pollEvery     time.Duration
	backoff       time.Duration
	pendingTTL    time.Duration

	mu      sync.Mutex
	running map[string]*runningConsumer

	pendingMu sync.Mutex
	pending   map[workflow.ID]time.Time
}

func newQueueManager(deps queueManagerDeps) *queueManager {
	m := &queueManager{
		queueManagerDeps: deps,
		newConsumer:      queue.New,
		logf:             func(string, ...any) {},
		createTimeout:    queueCreateTimeout,
		pollEvery:        50 * time.Millisecond,
		backoff:          queueRestartBackoff,
		pendingTTL:       queuePendingTTL,
		running:          make(map[string]*runningConsumer),
		pending:          make(map[workflow.ID]time.Time),
	}
	m.listRoutes = m.routes
	return m
}

func (m *queueManager) routes() ([]queueRoute, error) {
	schemas, err := m.graphService.ListSchemas()
	if err != nil {
		return nil, err
	}
	routes := make([]queueRoute, 0)
	for _, item := range schemas {
		graph, gErr := m.graphService.FindByID(item.SchemaID)
		if gErr != nil {
			continue
		}
		tc := graph.Schema().TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerQueue || tc.Queue == nil {
			continue
		}
		routes = append(routes, queueRoute{schemaID: graph.Schema().ID, cfg: *tc.Queue})
	}
	return routes, nil
}

// sync starts consumers for new or changed queue triggers and stops the ones that are gone.
func (m *queueManager) sync() error {
	routes, err := m.listRoutes()
	if err != nil {
		return err
	}
	want := make(map[string]queueRoute, len(routes))
	for _, r := range routes {
		want[r.schemaID] = r
	}

	m.mu.Lock()
	var stop []*runningConsumer
	for id, rc := range m.running {
		if r, ok := want[id]; !ok || r.signature() != rc.signature {
			stop = append(stop, rc)
			delete(m.running, id)
		}
	}
	var start []queueRoute
	for id, r := range want {
		if _, ok := m.running[id]; !ok {
			start = append(start, r)
		}
	}
	m.mu.Unlock()

	for _, rc := range stop {
		rc.cancel()
		<-rc.done
	}
	for _, r := range start {
		if err := m.start(r); err != nil {
			m.logf("queue trigger for schema %s not started: %s", r.schemaID, err)
		}
	}
	return nil
}

func (m *queueManager) start(r queueRoute) error {
	env := m.environment(r)
	creds, err := m.credentials(r, env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	consumer, err := m.newConsumer(ctx, queue.Config{
		Driver: r.cfg.Driver, Queue: r.cfg.Queue, Subscription: r.cfg.Subscription, Project: r.cfg.Project,
		Region: r.cfg.Region, Namespace: r.cfg.Namespace, Endpoint: r.cfg.Endpoint,
		Concurrency: r.cfg.Concurrency, Credentials: creds,
		Logf: func(format string, args ...any) { m.logf("queue trigger for schema "+r.schemaID+": "+format, args...) },
	})
	if err != nil {
		cancel()
		return err
	}
	rc := &runningConsumer{signature: r.signature(), cancel: cancel, done: make(chan struct{})}
	m.mu.Lock()
	m.running[r.schemaID] = rc
	m.mu.Unlock()

	go m.run(ctx, r, env, consumer, rc.done)
	return nil
}

// run keeps the consumer alive: a broker error restarts it after a growing pause.
func (m *queueManager) run(ctx context.Context, r queueRoute, env string, consumer queue.Consumer, done chan struct{}) {
	defer close(done)
	defer func() { _ = consumer.Close() }()
	handler := m.handler(r, env)
	wait := m.backoff
	for ctx.Err() == nil {
		err := consumer.Run(ctx, handler)
		if ctx.Err() != nil {
			return
		}
		m.logf("queue trigger for schema %s stopped, restarting in %s: %v", r.schemaID, wait, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, queueMaxRestartPeriod)
	}
}

func (m *queueManager) environment(r queueRoute) string {
	if r.cfg.Environment != "" {
		return r.cfg.Environment
	}
	return m.defaultEnv
}

func (m *queueManager) credentials(r queueRoute, env string) (map[string]string, error) {
	out := map[string]string{}
	if r.cfg.Credential == "" || m.secrets == nil {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, field := range queue.CredentialFields[r.cfg.Driver] {
		v, err := m.secrets.Resolve(ctx, secrets.Scope{Environment: env}, secrets.CredentialSecretName(r.cfg.Credential, field))
		if errors.Is(err, secrets.ErrSecretNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("credential %s: %w", r.cfg.Credential, err)
		}
		out[field] = v.Reveal()
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("credential %s has none of the fields %v", r.cfg.Credential, queue.CredentialFields[r.cfg.Driver])
	}
	return out, nil
}

// queueNamespace scopes the workflow ids derived from queue messages.
var queueNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://github.com/open-source-cloud/fuse/queue-trigger"))

// queueWorkflowID derives the workflow id from the schema and the message, so every replica
// and every redelivery of one message names the same workflow. The workflow handler claims
// the id before it runs (ADR-0018), so two replicas that receive the same message start it once.
func queueWorkflowID(schemaID string, msg queue.Message) workflow.ID {
	return workflow.ID(uuid.NewSHA1(queueNamespace, []byte(schemaID+"\x00"+messageIdentity(msg))).String())
}

// handler starts one workflow per message and returns nil (ack) only once the workflow
// is saved. A redelivered message maps to the same workflow id: when that workflow exists
// it is acked, and while its trigger is still pending here it is not sent again.
func (m *queueManager) handler(r queueRoute, env string) queue.Handler {
	return func(ctx context.Context, msg queue.Message) error {
		workflowID := queueWorkflowID(r.schemaID, msg)
		if m.workflows.Exists(workflowID.String()) {
			m.donePending(workflowID)
			return nil
		}
		if m.markPending(workflowID) {
			trigger := messaging.NewTriggerWorkflowWithInputAndEnvMessage(r.schemaID, workflowID, messageInput(r, msg), env)
			if err := m.send(trigger); err != nil {
				m.donePending(workflowID)
				return fmt.Errorf("start workflow: %w", err)
			}
		}
		if err := m.waitCreated(ctx, workflowID); err != nil {
			return err
		}
		m.donePending(workflowID)
		return nil
	}
}

// markPending records that a trigger for id is being sent and reports whether the caller
// should send it. A trigger sent less than queuePendingTTL ago is still queued in the
// supervisor (for example behind a concurrency limit), so it is not sent twice; after that
// it is treated as lost and sent again.
func (m *queueManager) markPending(id workflow.ID) bool {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()
	now := time.Now()
	if at, ok := m.pending[id]; ok && now.Sub(at) < m.pendingTTL {
		return false
	}
	m.pending[id] = now
	return true
}

func (m *queueManager) donePending(id workflow.ID) {
	m.pendingMu.Lock()
	delete(m.pending, id)
	m.pendingMu.Unlock()
}

func (m *queueManager) waitCreated(ctx context.Context, id workflow.ID) error {
	deadline := time.NewTimer(m.createTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(m.pollEvery)
	defer tick.Stop()
	for {
		if m.workflows.Exists(id.String()) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("workflow %s was not created within %s", id, m.createTimeout)
		case <-tick.C:
		}
	}
}

func messageIdentity(msg queue.Message) string {
	if msg.ID != "" {
		return "id:" + msg.ID
	}
	return fmt.Sprintf("sha:%x", sha256.Sum256(msg.Body))
}

// messageInput is the trigger input for a message. A JSON body is decoded so edges can map
// its fields ("start.body.orderId"); any other body is passed as text.
func messageInput(r queueRoute, msg queue.Message) map[string]any {
	var body any = string(msg.Body)
	if json.Valid(msg.Body) {
		var decoded any
		if json.Unmarshal(msg.Body, &decoded) == nil {
			body = decoded
		}
	}
	attrs := make(map[string]any, len(msg.Attributes))
	for k, v := range msg.Attributes {
		attrs[k] = v
	}
	in := map[string]any{
		"messageId":     msg.ID,
		"body":          body,
		"attributes":    attrs,
		"deliveryCount": msg.DeliveryCount,
		"driver":        r.cfg.Driver,
	}
	if !msg.PublishedAt.IsZero() {
		in["publishedAt"] = msg.PublishedAt.UTC().Format(time.RFC3339Nano)
	}
	return in
}

func (m *queueManager) size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.running)
}

func (m *queueManager) stopAll() {
	m.mu.Lock()
	running := m.running
	m.running = make(map[string]*runningConsumer)
	m.mu.Unlock()
	for _, rc := range running {
		rc.cancel()
		<-rc.done
	}
}
