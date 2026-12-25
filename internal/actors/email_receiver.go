package actors

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/email"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const emailRoutesResync = 30 * time.Second

type emailResync struct{}

// EmailReceiverFactory is a factory for creating EmailReceiver actors
type EmailReceiverFactory ActorFactory[*EmailReceiver]

// NewEmailReceiverFactory creates a new EmailReceiverFactory
func NewEmailReceiverFactory(
	cfg *config.Config,
	graphService services.GraphService,
	objects objectstore.ObjectStore,
	idempotencyStore idempotency.Store,
	tracker *activity.Tracker,
) *EmailReceiverFactory {
	return &EmailReceiverFactory{
		Factory: func() gen.ProcessBehavior {
			return &EmailReceiver{
				cfg:     cfg.Email,
				router:  newEmailRouter(graphService, files.New(objects), idempotencyStore, cfg.Idempotency.EmailTTL),
				tracker: tracker,
			}
		},
	}
}

// EmailReceiver runs the built-in SMTP receiver (EMAIL_SMTP_ADDR) and starts
// workflows whose trigger is of type "email". It is idle when the address is empty.
type EmailReceiver struct {
	act.Actor

	cfg      config.EmailConfig
	router   *emailRouter
	receiver *email.Receiver
	tracker  *activity.Tracker
	lastSync time.Time
}

// Init loads the e-mail routes and starts listening
func (a *EmailReceiver) Init(_ ...any) error {
	if a.cfg.SMTPAddr == "" {
		return nil
	}
	a.router.send = func(msg messaging.Message) error {
		return a.Node().Send(gen.Atom(actornames.WorkflowSupervisorName), msg)
	}
	a.router.logf = func(format string, args ...any) { a.Log().Warning(format, args...) }
	a.lastSync = time.Now()
	if err := a.router.reload(); err != nil {
		a.Log().Error("email receiver: failed to load routes: %s", err)
	}

	tlsConfig, err := a.tlsConfig()
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", a.cfg.SMTPAddr)
	if err != nil {
		return fmt.Errorf("email receiver: listen %s: %w", a.cfg.SMTPAddr, err)
	}
	a.receiver = email.NewReceiver(email.ReceiverOptions{
		Domain:        a.cfg.Domain,
		MaxBytes:      a.cfg.MaxBytes,
		MaxRecipients: a.cfg.MaxRecipients,
		TLS:           tlsConfig,
	}, a.router)
	go func() {
		if serveErr := a.receiver.Serve(l); serveErr != nil {
			a.Log().Error("email receiver stopped: %s", serveErr)
		}
	}()
	a.scheduleResync()
	a.Log().Info("email receiver listening on %s with %d routes", l.Addr(), a.router.size())
	return nil
}

func (a *EmailReceiver) tlsConfig() (*tls.Config, error) {
	if a.cfg.TLSCertFile == "" || a.cfg.TLSKeyFile == "" {
		return nil, nil
	}
	cert, err := tls.LoadX509KeyPair(a.cfg.TLSCertFile, a.cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("email receiver: load TLS key pair: %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

func (a *EmailReceiver) scheduleResync() {
	if _, err := a.SendAfter(a.PID(), emailResync{}, emailRoutesResync); err != nil {
		a.Log().Warning("email receiver: failed to schedule resync: %s", err)
	}
}

// HandleMessage reloads the routes so schemas saved after startup are picked up
func (a *EmailReceiver) HandleMessage(_ gen.PID, message any) error {
	if _, ok := message.(emailResync); ok {
		if !a.tracker.Skip(a.lastSync) {
			a.lastSync = time.Now()
			if err := a.router.reload(); err != nil {
				a.Log().Warning("email receiver: failed to reload routes: %s", err)
			}
		}
		a.scheduleResync()
	}
	return nil
}

// Terminate stops the SMTP server
func (a *EmailReceiver) Terminate(reason error) {
	if a.receiver != nil {
		_ = a.receiver.Close()
	}
	a.Log().Info("email receiver terminated: %s", reason)
}

type emailRoute struct {
	schemaID    string
	address     string
	environment string
}

// emailRouter maps recipients to schemas and starts the workflows. It is
// called from SMTP session goroutines, so the routes are guarded by a lock.
type emailRouter struct {
	schemas        triggerSchemas // used by reload only
	files          *files.Store
	idempotency    idempotency.Store
	idempotencyTTL time.Duration
	send           func(messaging.Message) error
	logf           func(format string, args ...any)
	warned         map[string]bool

	mu     sync.RWMutex
	routes []emailRoute
}

func newEmailRouter(graphService services.GraphService, store *files.Store, idem idempotency.Store, idemTTL time.Duration) *emailRouter {
	return &emailRouter{schemas: triggerSchemas{graphs: graphService}, files: store, idempotency: idem, idempotencyTTL: idemTTL, logf: func(string, ...any) {}}
}

// warnOnce logs, once per schema, that an email trigger has no address and gets no mail.
func (r *emailRouter) warnOnce(schemaID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warned == nil {
		r.warned = map[string]bool{}
	}
	if r.warned[schemaID] {
		return
	}
	r.warned[schemaID] = true
	r.logf("schema %s has trigger type email but no triggerConfig.email.address: it receives no mail", schemaID)
}

// reload reads the routes again. A schema that cannot be read now keeps its last route, so one
// failed read does not refuse its mail.
func (r *emailRouter) reload() error {
	r.mu.RLock()
	last := r.routes
	r.mu.RUnlock()
	routes := make([]emailRoute, 0, len(last))
	err := r.schemas.each(r.logf, func(graph *internalworkflow.Graph) {
		tc := graph.Schema().TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerEmail {
			return
		}
		if tc.Email == nil || tc.Email.Address == "" {
			r.warnOnce(graph.Schema().ID)
			return
		}
		routes = append(routes, emailRoute{schemaID: graph.Schema().ID, address: tc.Email.Address, environment: tc.Email.Environment})
	}, func(schemaID string) {
		for _, route := range last {
			if route.schemaID == schemaID {
				routes = append(routes, route)
			}
		}
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.routes = routes
	r.mu.Unlock()
	return nil
}

func (r *emailRouter) size() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.routes)
}

func (r *emailRouter) match(rcpt string) []emailRoute {
	// The routes can be older than the last change of a schema, so each match is checked.
	return slices.DeleteFunc(r.addressed(rcpt), func(route emailRoute) bool {
		return newExecutionRefusal(r.schemas.graphs, route.schemaID) != nil
	})
}

func (r *emailRouter) addressed(rcpt string) []emailRoute {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []emailRoute
	for _, route := range r.routes {
		if email.MatchAddress(route.address, rcpt) {
			out = append(out, route)
		}
	}
	return out
}

// Accepts implements email.Router
func (r *emailRouter) Accepts(rcpt string) bool {
	return len(r.match(rcpt)) > 0
}

// Deliver implements email.Router. Each schema starts once per message, even
// when several recipients match it or the sender retries. The message is read
// once without the object store to find its key, and attachments are saved only
// when at least one schema has not seen it yet.
func (r *emailRouter) Deliver(ctx context.Context, msg email.Inbound) error {
	headers, err := email.Parse(ctx, msg.Raw, nil)
	if err != nil {
		return err
	}
	msgKey := messageKey(headers, msg.Raw)

	var fresh []reservedRoute
	seen := make(map[string]bool)
	for _, rcpt := range msg.To {
		for _, route := range r.match(rcpt) {
			if seen[route.schemaID] {
				continue
			}
			seen[route.schemaID] = true
			key := fmt.Sprintf("email:%s:%s", route.schemaID, msgKey)
			workflowID := workflow.NewID()
			if existing, existed := r.idempotency.CheckAndSet(key, workflowID.String(), r.idempotencyTTL); existed {
				r.logf("email for schema %s already started workflow %s, skipping", route.schemaID, existing)
				continue
			}
			fresh = append(fresh, reservedRoute{route: route, key: key, workflowID: workflowID})
		}
	}
	if len(fresh) == 0 {
		return nil
	}

	parsed, err := email.Parse(ctx, msg.Raw, r.files)
	if err != nil {
		r.release(fresh)
		return err
	}
	for i, res := range fresh {
		if err := r.start(res, parsed, msg); err != nil {
			r.release(fresh[i:])
			return err
		}
	}
	return nil
}

// reservedRoute is a schema whose idempotency key this delivery holds
type reservedRoute struct {
	route      emailRoute
	key        string
	workflowID workflow.ID
}

// release drops the keys of routes that did not start, so the sender's retry can start them.
func (r *emailRouter) release(routes []reservedRoute) {
	for _, res := range routes {
		_ = r.idempotency.Delete(res.key)
	}
}

func (r *emailRouter) start(res reservedRoute, parsed map[string]any, msg email.Inbound) error {
	input := make(map[string]any, len(parsed)+1)
	for k, v := range parsed {
		input[k] = v
	}
	input["envelope"] = map[string]any{"from": msg.From, "to": msg.To}

	trigger := messaging.Message{
		Type: messaging.TriggerWorkflow,
		Args: messaging.TriggerWorkflowMessage{
			SchemaID:    res.route.schemaID,
			WorkflowID:  res.workflowID,
			Input:       input,
			Environment: res.route.environment,
		},
	}
	if err := r.send(trigger); err != nil {
		return fmt.Errorf("start workflow for schema %s: %w", res.route.schemaID, err)
	}
	return nil
}

func messageKey(parsed map[string]any, raw []byte) string {
	if id, ok := parsed["messageId"].(string); ok && strings.TrimSpace(id) != "" {
		return "id:" + strings.TrimSpace(id)
	}
	return fmt.Sprintf("sha:%x", sha256.Sum256(raw))
}
