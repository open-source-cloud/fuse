package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

const (
	queueResyncInterval   = 30 * time.Second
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
	tracker *activity.Tracker,
) *QueueTriggerFactory {
	return &QueueTriggerFactory{
		Factory: func() gen.ProcessBehavior {
			return &QueueTrigger{tracker: tracker, manager: newQueueManager(queueManagerDeps{
				graphService: graphService,
				secrets:      secretStore,
				workflows:    workflowRepo,
				defaultEnv:   cfg.Environment,
				allowAmbient: cfg.Cloud.AllowAmbientCredentials,
			})}
		},
	}
}

// QueueTrigger runs one consumer per schema with a queue trigger (ADR-0041) and keeps
// the set in step with the saved schemas.
type QueueTrigger struct {
	act.Actor
	manager  *queueManager
	tracker  *activity.Tracker
	lastSync time.Time
}

// Init starts the consumers for the schemas saved so far
func (a *QueueTrigger) Init(_ ...any) error {
	a.manager.send = func(msg messaging.Message) error {
		return a.Node().Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
	}
	a.manager.logf = func(format string, args ...any) { a.Log().Warning(format, args...) }
	a.lastSync = time.Now()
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
		if !a.tracker.Skip(a.lastSync) {
			a.lastSync = time.Now()
			if err := a.manager.sync(); err != nil {
				a.Log().Warning("queue trigger: failed to resync: %s", err)
			}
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
	allowAmbient bool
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
	schemas       triggerSchemas // used by sync only, like lastRoutes
	lastRoutes    []queueRoute

	mu      sync.Mutex
	running map[string]*runningConsumer
}

func newQueueManager(deps queueManagerDeps) *queueManager {
	m := &queueManager{
		queueManagerDeps: deps,
		newConsumer:      queue.New,
		logf:             func(string, ...any) {},
		createTimeout:    queueCreateTimeout,
		pollEvery:        50 * time.Millisecond,
		backoff:          queueRestartBackoff,
		running:          make(map[string]*runningConsumer),
		schemas:          triggerSchemas{graphs: deps.graphService},
	}
	m.listRoutes = m.routes
	return m
}

// routes returns the queue triggers of the saved schemas. A schema that cannot be read now keeps its
// last route, so one failed read does not stop its consumer.
func (m *queueManager) routes() ([]queueRoute, error) {
	routes := make([]queueRoute, 0, len(m.lastRoutes))
	err := m.schemas.each(m.logf, func(graph *internalworkflow.Graph) {
		tc := graph.Schema().TriggerConfig
		if tc != nil && tc.Type == internalworkflow.TriggerQueue && tc.Queue != nil {
			routes = append(routes, queueRoute{schemaID: graph.Schema().ID, cfg: *tc.Queue})
		}
	}, func(schemaID string) {
		for _, route := range m.lastRoutes {
			if route.schemaID == schemaID {
				routes = append(routes, route)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	m.lastRoutes = routes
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
		Concurrency: r.cfg.Concurrency, Credentials: creds, AllowAmbientCredentials: m.allowAmbient,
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

// handler starts one workflow per message and returns nil (ack) only once the workflow
// is saved. A redelivered message maps to the same workflow id: when that workflow exists it
// is acked; otherwise the trigger is sent again, and the supervisor drops it if the first one
// is still running or waiting for a concurrency slot.
func (m *queueManager) handler(r queueRoute, env string) queue.Handler {
	return func(ctx context.Context, msg queue.Message) error {
		workflowID := queue.WorkflowID(r.schemaID, msg)
		if m.workflows.Exists(workflowID.String()) {
			return nil
		}
		if refusal := newExecutionRefusal(m.graphService, r.schemaID); refusal != nil {
			m.stop(r)
			return fmt.Errorf("the message stays in the queue: %w", refusal)
		}
		trigger := messaging.NewTriggerWorkflowWithInputAndEnvMessage(r.schemaID, workflowID, queue.Input(r.cfg.Driver, msg), env)
		if err := m.send(trigger); err != nil {
			return fmt.Errorf("start workflow: %w", err)
		}
		return queue.WaitSaved(ctx, m.workflows.Exists, workflowID, m.createTimeout, m.pollEvery)
	}
}

// stop ends the consumer of a schema that was turned off or deleted, maybe on another replica, before
// the next sync does. A message that keeps coming back would end in the dead letter queue.
func (m *queueManager) stop(r queueRoute) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rc := m.running[r.schemaID]; rc != nil && rc.signature == r.signature() {
		delete(m.running, r.schemaID)
		rc.cancel()
	}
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
