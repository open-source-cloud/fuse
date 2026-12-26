package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/queue"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"google.golang.org/api/idtoken"
)

type (
	// WebhookHandler handles incoming webhook requests and triggers matching workflows
	WebhookHandler struct {
		Handler
		graphService       services.GraphService
		acceptor           services.WorkflowAcceptor
		secretStore        secrets.SecretStore
		defaultEnvironment string
		workflows          workflowExister
		googleToken        googleTokenValidator
		now                func() time.Time
		config             *config.Config
		contracts          *contract.Checker
		waiter             *runwait.Waiter
		apiKeys            services.APIKeyService
	}
	// WebhookHandlerFactory is a factory for creating WebhookHandler actors
	WebhookHandlerFactory HandlerFactory[*WebhookHandler]
)

// errSecretUnavailable is returned when a webhook secret reference cannot be resolved
var errSecretUnavailable = errors.New("webhook secret unavailable")

const (
	// WebhookHandlerName is the name of the WebhookHandler actor
	WebhookHandlerName = "webhook_handler"
	// WebhookHandlerPoolName is the name of the WebhookHandler pool
	WebhookHandlerPoolName = "webhook_handler_pool"
)

// NewWebhookHandlerFactory creates a new WebhookHandlerFactory. The secret store resolves
// {{secret:NAME}} and {{credential:ID.FIELD}} references in a webhook's secret and challenge token.
func NewWebhookHandlerFactory(
	graphService services.GraphService,
	acceptor services.WorkflowAcceptor,
	secretStore secrets.SecretStore,
	workflowRepo repositories.WorkflowRepository,
	cfg *config.Config,
	contracts *contract.Checker,
	waiter *runwait.Waiter,
	apiKeys services.APIKeyService,
) *WebhookHandlerFactory {
	return &WebhookHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &WebhookHandler{
				graphService:       graphService,
				acceptor:           acceptor,
				secretStore:        secretStore,
				defaultEnvironment: cfg.Environment,
				workflows:          workflowRepo,
				googleToken:        idtoken.Validate,
				now:                time.Now,
				config:             cfg,
				contracts:          contracts,
				waiter:             waiter,
				apiKeys:            apiKeys,
			}
		},
	}
}

// HandlePost handles incoming webhook requests (POST /v1/hooks/{path:.*})
// @Summary Handle incoming webhook
// @Description Routes incoming webhooks to the matching workflow trigger. Routes are looked up on
// @Description every request, so a schema saved on any replica is routed at once. A webhook whose
// @Description workflow declares an input only takes JSON that fits it, and one with a reply answers with
// @Description the result of the workflow. PUT, PATCH, DELETE and GET work the same way for a webhook
// @Description that has that method.
// @Tags webhooks
// @Accept json
// @Produce json
// @Param path path string true "Webhook path"
// @Success 200 {object} dtos.TriggerWorkflowResponse
// @Success 202 {object} dtos.WorkflowResultResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 405 {object} dtos.ErrorResponse
// @Failure 413 {object} dtos.ErrorResponse
// @Failure 415 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Failure 503 {string} string "a Pub/Sub message whose workflow is not saved yet"
// @Router /v1/hooks/{path} [post]
func (h *WebhookHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.serve(w, r)
}

// HandlePut handles a webhook with the method PUT
func (h *WebhookHandler) HandlePut(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.serve(w, r)
}

// HandlePatch handles a webhook with the method PATCH
func (h *WebhookHandler) HandlePatch(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.serve(w, r)
}

// HandleDelete handles a webhook with the method DELETE
func (h *WebhookHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.serve(w, r)
}

// call is a request to a webhook with everything needed to answer it.
type call struct {
	schema      *internalworkflow.GraphSchema
	webhook     *internalworkflow.WebhookConfig
	environment string
	request     *http.Request
	body        []byte
}

// refusal is a request that starts nothing. It holds the reply.
type refusal struct {
	status int
	body   dtos.ErrorResponse
}

func (r *refusal) Error() string { return r.body.Message }

func refuse(status int, code, message string) *refusal {
	return &refusal{status: status, body: dtos.ErrorResponse{Message: message, Code: code, Fields: EmptyFields}}
}

func (h *WebhookHandler) serve(w http.ResponseWriter, r *http.Request) error {
	schema, webhookCfg, err := h.lookup(r)
	if err != nil {
		return h.SendNotFound(w, err.Error(), EmptyFields)
	}
	typed := schema.Input != nil
	if method := webhookCfg.EffectiveMethod(); r.Method != method && (webhookCfg.IsAPI(typed) || r.Method != http.MethodPost) {
		w.Header().Set("Allow", method)
		return h.sendRefusal(w, refuse(http.StatusMethodNotAllowed, MethodNotAllowed, "this webhook only accepts "+method))
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return h.SendBadRequest(w, fmt.Errorf("failed to read request body"), EmptyFields)
	}
	c := &call{schema: schema, webhook: webhookCfg, environment: h.environment(webhookCfg), request: r, body: body}
	if err := h.authorize(c); err != nil {
		return h.sendRefusal(w, err)
	}
	if webhookCfg.Format == internalworkflow.WebhookFormatPubSub {
		return h.handlePubSub(r.Context(), w, schema.ID, c.environment, body)
	}
	input, err := h.input(c)
	if err != nil {
		return h.sendRefusal(w, err)
	}

	input = markFailureNotice(input, r.Header)

	workflowID, repeatable := messageWorkflowID(c)
	err = h.acceptor.Accept(schema.ID, workflowID, input, c.environment)
	if repeatable && errors.Is(err, repositories.ErrWorkflowExists) {
		return h.reply(w, r, c, workflowID.String())
	}
	if err != nil {
		return h.sendNotAccepted(w, schema.ID, err)
	}
	h.startAccepted(schema.ID, workflowID, input, c.environment)
	return h.reply(w, r, c, workflowID.String())
}

// messageWorkflowID returns the id of the workflow to start. A signed Svix message has an id that stays
// the same when it is sent again, so the workflow gets an id made from it, and true.
func messageWorkflowID(c *call) (workflow.ID, bool) {
	verify := c.webhook.Verify
	if c.webhook.Secret == "" || verify == nil || verify.Type != internalworkflow.WebhookVerifySvix {
		return workflow.NewID(), false
	}
	_, id := svixHeaders(c.request.Header)
	return queue.WorkflowID(c.schema.ID, queue.Message{ID: id}), true
}

func (h *WebhookHandler) sendRefusal(w http.ResponseWriter, err error) error {
	var refused *refusal
	if !errors.As(err, &refused) {
		return h.SendInternalError(w, err)
	}
	if refused.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="fuse"`)
	}
	return h.SendJSON(w, refused.status, refused.body)
}

// reply answers with the fixed response, with the result of the workflow, or with its id.
func (h *WebhookHandler) reply(w http.ResponseWriter, r *http.Request, c *call, workflowID string) error {
	if resp := c.webhook.Response; resp != nil {
		return writeWebhookResponse(w, resp)
	}
	schemaID, replyCfg := c.schema.ID, c.webhook.Reply
	if replyCfg == nil {
		return h.SendJSON(w, http.StatusOK, dtos.TriggerWorkflowResponse{SchemaID: schemaID, WorkflowID: workflowID, Code: "OK"})
	}
	wait := replyCfg.Wait.Duration()
	if wait <= 0 {
		wait = h.waiter.MaxWait()
	}
	address := resultAddress(h.config, workflowID)
	waiter := h.waiter
	replyLater(w, r, func(w http.ResponseWriter, r *http.Request) {
		run, err := waiter.Wait(r.Context(), workflowID, wait)
		if errors.Is(err, repositories.ErrWorkflowNotFound) {
			run, err = notStarted(schemaID, workflowID), nil
		}
		if err != nil {
			writeWaitError(w, r, err)
			return
		}
		_ = webhookReply(w, replyCfg, run, address)
	})
	return nil
}

// markFailureNotice marks the input of a workflow started by the notice about a failure, which then
// sends none of its own (ADR-0057). Only the header counts, not a field of the body.
func markFailureNotice(input map[string]any, header http.Header) map[string]any {
	delete(input, internalworkflow.FailureNoticeInputKey)
	if header.Get(services.FailureNoticeHeader) == "" {
		return input
	}
	if input == nil {
		input = make(map[string]any, 1)
	}
	input[internalworkflow.FailureNoticeInputKey] = true
	return input
}

// HandleGet answers the verification handshake of providers such as Meta (GET /v1/hooks/{path:.*})
// @Summary Answer a webhook verification challenge
// @Description For a webhook with a challenge, GET ?hub.mode=subscribe&hub.verify_token=T&hub.challenge=C
// @Description returns C as text when T matches the configured token. A webhook with the method GET starts
// @Description its workflow instead.
// @Tags webhooks
// @Produce plain
// @Param path path string true "Webhook path"
// @Success 200 {string} string "the hub.challenge value"
// @Failure 403 {string} string "token mismatch"
// @Failure 404 {object} dtos.NotFoundError
// @Router /v1/hooks/{path} [get]
func (h *WebhookHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	schema, webhookCfg, err := h.lookup(r)
	if err == nil && webhookCfg.EffectiveMethod() == http.MethodGet && webhookCfg.IsAPI(schema.Input != nil) {
		return h.serve(w, r)
	}
	if err != nil || webhookCfg.Challenge == nil {
		return h.SendNotFound(w, "no webhook challenge registered for this path", EmptyFields)
	}
	status, body := h.challenge(r.Context(), webhookCfg, r.URL.Query())
	return writeText(w, status, "text/plain; charset=utf-8", body)
}

// verify checks the request signature when the webhook has a secret. It returns the header that
// was checked; errSecretUnavailable means the secret reference could not be resolved.
func (h *WebhookHandler) verify(ctx context.Context, cfg *internalworkflow.WebhookConfig, environment string, header http.Header, body []byte) (string, error) {
	if cfg.Verify != nil && cfg.Verify.Type == internalworkflow.WebhookVerifyGoogle {
		return "Authorization", verifyGoogle(ctx, h.googleToken, cfg.Verify, header)
	}
	if cfg.Secret == "" {
		return "", nil
	}
	secret, err := h.resolve(ctx, environment, cfg.Secret)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errSecretUnavailable, err)
	}
	return verifyWebhook(cfg.Verify, header, body, secret, h.now())
}

// challenge answers a GET verification handshake with the status and plain text body to send.
func (h *WebhookHandler) challenge(ctx context.Context, cfg *internalworkflow.WebhookConfig, query url.Values) (int, string) {
	token, err := h.resolve(ctx, h.environment(cfg), cfg.Challenge.VerifyToken)
	if err != nil {
		h.Log().Error("webhook challenge token could not be resolved: %v", err)
		return http.StatusInternalServerError, "challenge token unavailable"
	}
	if query.Get("hub.mode") != "subscribe" || !constantTimeEqual(query.Get("hub.verify_token"), token) {
		return http.StatusForbidden, "forbidden"
	}
	return http.StatusOK, query.Get("hub.challenge")
}

func (h *WebhookHandler) lookup(r *http.Request) (*internalworkflow.GraphSchema, *internalworkflow.WebhookConfig, error) {
	webhookPath, err := h.GetPathParam(r, "path")
	if err != nil {
		return nil, nil, err
	}
	webhookPath = "/" + webhookPath
	schema, webhookCfg, err := h.resolveWebhook(webhookPath, r.Method)
	if err != nil {
		return nil, nil, fmt.Errorf("no webhook registered for path %s", webhookPath)
	}
	return schema, webhookCfg, nil
}

func (h *WebhookHandler) environment(cfg *internalworkflow.WebhookConfig) string {
	if cfg.Environment != "" {
		return cfg.Environment
	}
	return h.defaultEnvironment
}

// resolve replaces secret and credential references in value. A value without references is
// returned as is.
func (h *WebhookHandler) resolve(ctx context.Context, environment, value string) (string, error) {
	if !secrets.HasSecretRef(value) && !secrets.HasCredentialRef(value) {
		return value, nil
	}
	if h.secretStore == nil {
		return "", errors.New("webhook secret references a secret but no secret store is configured")
	}
	reveal := func(name string) (string, error) {
		sv, err := h.secretStore.Resolve(ctx, secrets.Scope{Environment: environment}, name)
		if err != nil {
			return "", fmt.Errorf("resolve webhook secret: %w", err)
		}
		return sv.Reveal(), nil
	}
	resolved, err := secrets.ReplaceSecretRefs(value, reveal)
	if err != nil {
		return "", err
	}
	return secrets.ReplaceCredentialRefs(resolved, reveal)
}

func writeWebhookResponse(w http.ResponseWriter, resp *internalworkflow.WebhookResponse) error {
	status := resp.Status
	if status == 0 {
		status = http.StatusOK
	}
	contentType := resp.ContentType
	if contentType == "" {
		contentType = "text/plain; charset=utf-8"
	}
	return writeText(w, status, contentType, resp.Body)
}

func writeText(w http.ResponseWriter, status int, contentType, body string) error {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, err := io.WriteString(w, body) //nolint:gosec // the workflow author chooses the body and its content type
	return err
}

// resolveWebhook finds the webhook of a path. When several have it, the one with the method of the
// request wins, so one path can read with GET and write with POST.
func (h *WebhookHandler) resolveWebhook(path, method string) (*internalworkflow.GraphSchema, *internalworkflow.WebhookConfig, error) {
	schemas, err := h.graphService.ListSchemas()
	if err != nil {
		return nil, nil, err
	}

	var found *internalworkflow.GraphSchema
	for _, item := range schemas {
		graph, gErr := h.graphService.FindByID(item.SchemaID)
		if gErr != nil || graph.Disabled() != nil {
			continue
		}
		schema := graph.Schema()
		tc := schema.TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerWebhook || tc.Webhook == nil || tc.Webhook.Path != path {
			continue
		}
		if tc.Webhook.EffectiveMethod() == method {
			return &schema, tc.Webhook, nil
		}
		if found == nil {
			found = &schema
		}
	}
	if found == nil {
		return nil, nil, fmt.Errorf("no webhook for path %s", path)
	}
	return found, found.TriggerConfig.Webhook, nil
}

// BindJSONBytes decodes JSON from raw bytes
func (h *WebhookHandler) BindJSONBytes(data []byte, v any) error {
	return json.Unmarshal(data, v)
}
