// Package handlers HTTP Fiber handles
package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

type (
	// TriggerWorkflowHandler is the handler for the TriggerWorkflow endpoint
	TriggerWorkflowHandler struct {
		Handler
		idempotencyStore   idempotency.Store
		idempotencyTTL     time.Duration
		defaultEnvironment string
		environmentService services.EnvironmentService
		acceptor           services.WorkflowAcceptor
	}
	// TriggerWorkflowHandlerFactory is a factory for creating TriggerWorkflowHandler actors
	TriggerWorkflowHandlerFactory HandlerFactory[*TriggerWorkflowHandler]
)

const (
	// TriggerWorkflowHandlerName is the name of the TriggerWorkflowHandler actor
	TriggerWorkflowHandlerName = "trigger_workflow_handler"
	// TriggerWorkflowHandlerPoolName is the name of the TriggerWorkflowHandler pool
	TriggerWorkflowHandlerPoolName = "trigger_workflow_handler_pool"
	// WorkflowSupervisorName is the name of the WorkflowSupervisor actor
	WorkflowSupervisorName = "workflow_sup"
)

// NewTriggerWorkflowHandlerFactory creates a new TriggerWorkflowHandlerFactory
func NewTriggerWorkflowHandlerFactory(store idempotency.Store, cfg *config.Config, environmentService services.EnvironmentService, acceptor services.WorkflowAcceptor) *TriggerWorkflowHandlerFactory {
	return &TriggerWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &TriggerWorkflowHandler{
				idempotencyStore:   store,
				idempotencyTTL:     cfg.Idempotency.TTL,
				defaultEnvironment: cfg.Environment,
				environmentService: environmentService,
				acceptor:           acceptor,
			}
		},
	}
}

// HandlePost handles the http TriggerWorkflow endpoint (POST /v1/workflows/trigger)
// @Summary Trigger workflow execution
// @Description Triggers a new workflow instance from a schema
// @Tags workflows
// @Accept json
// @Produce json
// @Param request body dtos.TriggerWorkflowRequest true "Trigger Request"
// @Success 200 {object} dtos.TriggerWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/trigger [post]
func (h *TriggerWorkflowHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Info("received trigger workflow request from: %v remoteAddr: %s", from, r.RemoteAddr)

	var req dtos.TriggerWorkflowRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}

	if req.SchemaID == "" {
		return h.SendBadRequest(w, fmt.Errorf("schemaID is required"), []string{"schemaID"})
	}

	// Check idempotency key
	if req.IdempotencyKey != "" {
		if existingID, exists := h.idempotencyStore.Check(req.IdempotencyKey); exists {
			return h.sendDeduplicated(w, req.SchemaID, existingID)
		}
	}

	environment := req.Environment
	if environment == "" {
		environment = h.defaultEnvironment
	}
	if !h.environmentService.IsValid(environment) {
		return h.SendBadRequest(w, fmt.Errorf("unknown environment %q", environment), []string{"environment"})
	}

	workflowID := workflow.NewID()
	// Claim the key before the trigger is sent, so of two equal requests that arrive together only
	// one starts a workflow.
	if req.IdempotencyKey != "" {
		if existingID, existed := h.idempotencyStore.CheckAndSet(req.IdempotencyKey, workflowID.String(), h.idempotencyTTL); existed {
			return h.sendDeduplicated(w, req.SchemaID, existingID)
		}
	}

	if err := h.acceptor.Accept(req.SchemaID, workflowID, req.Input, environment); err != nil {
		// Nothing was saved, so a new attempt must be able to use the key.
		if req.IdempotencyKey != "" {
			if delErr := h.idempotencyStore.Delete(req.IdempotencyKey); delErr != nil {
				h.Log().Warning("failed to release idempotency key: %s", delErr)
			}
		}
		if errors.Is(err, repositories.ErrGraphNotFound) {
			return h.SendNotFound(w, fmt.Sprintf("schema %s not found", req.SchemaID), []string{"schemaID"})
		}
		return h.SendInternalError(w, err)
	}
	h.startAccepted(req.SchemaID, workflowID, req.Input, environment)

	return h.SendJSON(w, http.StatusOK, dtos.TriggerWorkflowResponse{
		SchemaID:    req.SchemaID,
		WorkflowID:  workflowID.String(),
		Code:        "OK",
		Environment: environment,
	})
}

// sendDeduplicated answers a request whose idempotency key already started a workflow.
func (h *TriggerWorkflowHandler) sendDeduplicated(w http.ResponseWriter, schemaID, workflowID string) error {
	return h.SendJSON(w, http.StatusOK, dtos.TriggerWorkflowResponse{
		SchemaID:     schemaID,
		WorkflowID:   workflowID,
		Code:         "OK",
		Deduplicated: true,
	})
}

// startAccepted tells the workflow supervisor to start a workflow that is already saved. When the
// message cannot be sent, the claim sweep or the recovery starts the workflow (ADR-0018).
func (h *Handler) startAccepted(schemaID string, id workflow.ID, input map[string]any, environment string) {
	msg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(schemaID, id, input, environment)
	if err := h.Send(WorkflowSupervisorName, msg); err != nil {
		h.Log().Error("workflow %s is saved but could not be started now: %s", id, err)
	}
}
