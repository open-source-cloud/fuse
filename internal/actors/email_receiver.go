package actors

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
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

const (
	emailRoutesResync      = 30 * time.Second
	emailIdempotencyWindow = 24 * time.Hour
)

type emailResync struct{}

// EmailReceiverFactory is a factory for creating EmailReceiver actors
type EmailReceiverFactory ActorFactory[*EmailReceiver]

// NewEmailReceiverFactory creates a new EmailReceiverFactory
func NewEmailReceiverFactory(
	cfg *config.Config,
	graphService services.GraphService,
	objects objectstore.ObjectStore,
	idempotencyStore idempotency.Store,
) *EmailReceiverFactory {
	return &EmailReceiverFactory{
		Factory: func() gen.ProcessBehavior {
			return &EmailReceiver{
				cfg:    cfg.Email,
				router: newEmailRouter(graphService, files.New(objects), idempotencyStore),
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
		if err := a.router.reload(); err != nil {
			a.Log().Warning("email receiver: failed to reload routes: %s", err)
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
	graphService services.GraphService
	files        *files.Store
	idempotency  idempotency.Store
	send         func(messaging.Message) error
	logf         func(format string, args ...any)

	mu     sync.RWMutex
	routes []emailRoute
}

func newEmailRouter(graphService services.GraphService, store *files.Store, idem idempotency.Store) *emailRouter {
	return &emailRouter{graphService: graphService, files: store, idempotency: idem, logf: func(string, ...any) {}}
}

func (r *emailRouter) reload() error {
	schemas, err := r.graphService.ListSchemas()
	if err != nil {
		return err
	}
	routes := make([]emailRoute, 0)
	for _, item := range schemas {
		graph, gErr := r.graphService.FindByID(item.SchemaID)
		if gErr != nil {
			continue
		}
		tc := graph.Schema().TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerEmail || tc.Email == nil {
			continue
		}
		routes = append(routes, emailRoute{schemaID: graph.Schema().ID, address: tc.Email.Address, environment: tc.Email.Environment})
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
// when several recipients match it or the sender retries.
func (r *emailRouter) Deliver(ctx context.Context, msg email.Inbound) error {
	parsed, err := email.Parse(ctx, msg.Raw, r.files)
	if err != nil {
		return err
	}
	msgKey := messageKey(parsed, msg.Raw)

	seen := make(map[string]bool)
	for _, rcpt := range msg.To {
		for _, route := range r.match(rcpt) {
			if seen[route.schemaID] {
				continue
			}
			seen[route.schemaID] = true
			if err := r.start(route, msgKey, parsed, msg); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *emailRouter) start(route emailRoute, msgKey string, parsed map[string]any, msg email.Inbound) error {
	key := fmt.Sprintf("email:%s:%s", route.schemaID, msgKey)
	workflowID := workflow.NewID()
	if existing, existed := r.idempotency.CheckAndSet(key, workflowID.String(), emailIdempotencyWindow); existed {
		r.logf("email for schema %s already started workflow %s, skipping", route.schemaID, existing)
		return nil
	}

	input := make(map[string]any, len(parsed)+1)
	for k, v := range parsed {
		input[k] = v
	}
	input["envelope"] = map[string]any{"from": msg.From, "to": msg.To}

	trigger := messaging.Message{
		Type: messaging.TriggerWorkflow,
		Args: messaging.TriggerWorkflowMessage{
			SchemaID:    route.schemaID,
			WorkflowID:  workflowID,
			Input:       input,
			Environment: route.environment,
		},
	}
	if err := r.send(trigger); err != nil {
		_ = r.idempotency.Delete(key)
		return fmt.Errorf("start workflow for schema %s: %w", route.schemaID, err)
	}
	return nil
}

func messageKey(parsed map[string]any, raw []byte) string {
	if id, ok := parsed["messageId"].(string); ok && strings.TrimSpace(id) != "" {
		return "id:" + strings.TrimSpace(id)
	}
	return fmt.Sprintf("sha:%x", sha256.Sum256(raw))
}
