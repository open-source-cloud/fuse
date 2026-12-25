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
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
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
func NewWebhookHandlerFactory(graphService services.GraphService, acceptor services.WorkflowAcceptor, secretStore secrets.SecretStore, workflowRepo repositories.WorkflowRepository, cfg *config.Config) *WebhookHandlerFactory {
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
			}
		},
	}
}

// HandlePost handles incoming webhook requests (POST /v1/hooks/{path:.*})
// @Summary Handle incoming webhook
// @Description Routes incoming webhooks to the matching workflow trigger. Routes are looked up on
// @Description every request, so a schema saved on any replica is routed at once.
// @Tags webhooks
// @Accept json
// @Produce json
// @Param path path string true "Webhook path"
// @Success 200 {object} dtos.TriggerWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Failure 503 {string} string "a Pub/Sub message whose workflow is not saved yet"
// @Router /v1/hooks/{path} [post]
func (h *WebhookHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	schemaID, webhookCfg, err := h.lookup(r)
	if err != nil {
		return h.SendNotFound(w, err.Error(), EmptyFields)
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return h.SendBadRequest(w, fmt.Errorf("failed to read request body"), EmptyFields)
	}

	environment := h.environment(webhookCfg)
	if header, verifyErr := h.verify(r.Context(), webhookCfg, environment, r.Header, body); verifyErr != nil {
		if errors.Is(verifyErr, errSecretUnavailable) {
			return h.SendInternalError(w, verifyErr)
		}
		return h.SendBadRequest(w, verifyErr, []string{header})
	}

	if webhookCfg.Format == internalworkflow.WebhookFormatPubSub {
		return h.handlePubSub(r.Context(), w, schemaID, environment, body)
	}

	// Parse body as input data
	var input map[string]any
	if len(body) > 0 {
		if bindErr := h.BindJSONBytes(body, &input); bindErr != nil {
			// If not JSON, pass raw body as "body" field
			input = map[string]any{"body": string(body)}
		}
	}

	input = markFailureNotice(input, r.Header)

	workflowID := workflow.NewID()
	if err := h.acceptor.Accept(schemaID, workflowID, input, environment); err != nil {
		return h.SendInternalError(w, err)
	}
	h.startAccepted(schemaID, workflowID, input, environment)

	if resp := webhookCfg.Response; resp != nil {
		return writeWebhookResponse(w, resp)
	}
	return h.SendJSON(w, http.StatusOK, dtos.TriggerWorkflowResponse{
		SchemaID:   schemaID,
		WorkflowID: workflowID.String(),
		Code:       "OK",
	})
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
// @Description returns C as text when T matches the configured token.
// @Tags webhooks
// @Produce plain
// @Param path path string true "Webhook path"
// @Success 200 {string} string "the hub.challenge value"
// @Failure 403 {string} string "token mismatch"
// @Failure 404 {object} dtos.NotFoundError
// @Router /v1/hooks/{path} [get]
func (h *WebhookHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	_, webhookCfg, err := h.lookup(r)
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
		h.Log().Error("webhook challenge token could not be resolved", "error", err)
		return http.StatusInternalServerError, "challenge token unavailable"
	}
	if query.Get("hub.mode") != "subscribe" || !constantTimeEqual(query.Get("hub.verify_token"), token) {
		return http.StatusForbidden, "forbidden"
	}
	return http.StatusOK, query.Get("hub.challenge")
}

func (h *WebhookHandler) lookup(r *http.Request) (string, *internalworkflow.WebhookConfig, error) {
	webhookPath, err := h.GetPathParam(r, "path")
	if err != nil {
		return "", nil, err
	}
	webhookPath = "/" + webhookPath
	schemaID, webhookCfg, err := h.resolveWebhook(webhookPath)
	if err != nil {
		return "", nil, fmt.Errorf("no webhook registered for path %s", webhookPath)
	}
	return schemaID, webhookCfg, nil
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

func (h *WebhookHandler) resolveWebhook(path string) (string, *internalworkflow.WebhookConfig, error) {
	schemas, err := h.graphService.ListSchemas()
	if err != nil {
		return "", nil, err
	}

	for _, item := range schemas {
		graph, gErr := h.graphService.FindByID(item.SchemaID)
		if gErr != nil {
			continue
		}
		tc := graph.Schema().TriggerConfig
		if tc == nil || tc.Type != internalworkflow.TriggerWebhook || tc.Webhook == nil {
			continue
		}
		if tc.Webhook.Path == path {
			return graph.Schema().ID, tc.Webhook, nil
		}
	}

	return "", nil, fmt.Errorf("no webhook for path %s", path)
}

// BindJSONBytes decodes JSON from raw bytes
func (h *WebhookHandler) BindJSONBytes(data []byte, v any) error {
	return json.Unmarshal(data, v)
}
