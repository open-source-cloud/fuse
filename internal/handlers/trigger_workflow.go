// Package handlers HTTP Fiber handles
package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/open-source-cloud/fuse/pkg/workflow"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/idempotency"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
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
		graphService       services.GraphService
		config             *config.Config
		contracts          *contract.Checker
		waiter             *runwait.Waiter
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
	// MaxTriggerBody is the largest request that starts a workflow. Without a limit one request can
	// hold a worker and the memory of the engine. Larger data goes in as a file.
	MaxTriggerBody = 32 << 20
	// WorkflowSupervisorName is the name of the WorkflowSupervisor actor
	WorkflowSupervisorName = actornames.WorkflowSupervisorName
)

// NewTriggerWorkflowHandlerFactory creates a new TriggerWorkflowHandlerFactory
func NewTriggerWorkflowHandlerFactory(store idempotency.Store, cfg *config.Config, environmentService services.EnvironmentService, graphService services.GraphService, contracts *contract.Checker, waiter *runwait.Waiter, acceptor services.WorkflowAcceptor) *TriggerWorkflowHandlerFactory {
	return &TriggerWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &TriggerWorkflowHandler{
				idempotencyStore:   store,
				idempotencyTTL:     cfg.Idempotency.TTL,
				defaultEnvironment: cfg.Environment,
				environmentService: environmentService,
				graphService:       graphService,
				config:             cfg,
				contracts:          contracts,
				waiter:             waiter,
				acceptor:           acceptor,
			}
		},
	}
}

// HandlePost handles the http TriggerWorkflow endpoint (POST /v1/workflows/trigger)
// @Summary Trigger workflow execution
// @Description Triggers a new workflow instance from a schema. An input that does not fit the input the
// @Description schema declares is refused before anything starts. With wait, the reply has the result
// @Description when the workflow ends in time, and is a 202 with the address of the result otherwise.
// @Tags workflows
// @Accept json
// @Produce json
// @Param request body dtos.TriggerWorkflowRequest true "Trigger Request"
// @Success 200 {object} dtos.TriggerWorkflowResponse
// @Success 202 {object} dtos.TriggerWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 413 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/trigger [post]
func (h *TriggerWorkflowHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received trigger workflow request from: %v remoteAddr: %s", from, r.RemoteAddr)

	var req dtos.TriggerWorkflowRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}

	if req.SchemaID == "" {
		return h.SendBadRequest(w, fmt.Errorf("schemaID is required"), []string{"schemaID"})
	}

	wait, err := parseWait(req.Wait)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"wait"})
	}

	if req.IdempotencyKey != "" {
		if existingID, exists := h.idempotencyStore.Check(req.IdempotencyKey); exists && h.acceptor.Accepted(workflow.ID(existingID)) {
			return h.sendDeduplicated(w, r, req.SchemaID, existingID, wait)
		}
	}

	environment := req.Environment
	if environment == "" {
		environment = h.defaultEnvironment
	}
	if !h.environmentService.IsValid(environment) {
		return h.SendBadRequest(w, fmt.Errorf("unknown environment %q", environment), []string{"environment"})
	}

	if refused, err := h.refuseInput(w, req); refused {
		return err
	}

	workflowID := workflow.NewID()
	// Claim the key before the trigger is sent, so of two equal requests that arrive together only
	// one starts a workflow.
	if req.IdempotencyKey != "" {
		if existingID, existed := h.idempotencyStore.CheckAndSet(req.IdempotencyKey, workflowID.String(), h.idempotencyTTL); existed {
			// Without a saved workflow, the node that claimed the key stopped too early or is about to
			// save it. This request saves it with the same ID, so only one of the two can.
			workflowID = workflow.ID(existingID)
			if h.acceptor.Accepted(workflowID) {
				return h.sendDeduplicated(w, r, req.SchemaID, existingID, wait)
			}
		}
	}

	err = h.accept(req, workflowID, environment)
	if errors.Is(err, repositories.ErrWorkflowExists) {
		return h.sendDeduplicated(w, r, req.SchemaID, workflowID.String(), wait)
	}
	if err != nil {
		return h.sendNotAccepted(w, req.SchemaID, err)
	}
	h.startAccepted(req.SchemaID, workflowID, req.Input, environment)

	return h.reply(w, r, wait, dtos.TriggerWorkflowResponse{
		SchemaID:    req.SchemaID,
		WorkflowID:  workflowID.String(),
		Code:        "OK",
		Environment: environment,
	})
}

// refuseInput answers a request for a schema that does not exist or is turned off, or whose input does
// not fit the one the schema declares, and reports whether it did. The workflow starts after this
// response, so all of it is caught here for the caller to know.
func (h *TriggerWorkflowHandler) refuseInput(w http.ResponseWriter, req dtos.TriggerWorkflowRequest) (bool, error) {
	graph, err := h.graphService.FindByID(req.SchemaID)
	if errors.Is(err, repositories.ErrGraphNotFound) {
		return true, h.SendNotFound(w, fmt.Sprintf("schema %s not found", req.SchemaID), []string{"schemaID"})
	}
	if err != nil {
		return true, h.SendInternalError(w, err)
	}
	if graph.Disabled() != nil {
		return true, h.sendNotAccepted(w, req.SchemaID, services.ErrSchemaDisabled)
	}
	schema := graph.Schema()
	err = h.contracts.Input(&schema, req.Input)
	var problems datamodel.Problems
	if errors.As(err, &problems) {
		return true, h.SendJSON(w, http.StatusBadRequest, invalidInput(problems))
	}
	if err != nil {
		return true, h.SendInternalError(w, err)
	}
	return false, nil
}

// accept saves the workflow. When it cannot, nothing was accepted, so the idempotency key is released
// for a new attempt.
func (h *TriggerWorkflowHandler) accept(req dtos.TriggerWorkflowRequest, id workflow.ID, environment string) error {
	err := h.acceptor.Accept(req.SchemaID, id, req.Input, environment)
	if err != nil && !errors.Is(err, repositories.ErrWorkflowExists) && req.IdempotencyKey != "" {
		if delErr := h.idempotencyStore.Delete(req.IdempotencyKey); delErr != nil {
			h.Log().Warning("failed to release idempotency key: %s", delErr)
		}
	}
	return err
}

// reply answers now, or with the result of the workflow when the caller waits for it.
func (h *TriggerWorkflowHandler) reply(w http.ResponseWriter, r *http.Request, wait time.Duration, response dtos.TriggerWorkflowResponse) error {
	if wait == 0 {
		return h.SendJSON(w, http.StatusOK, response)
	}
	address := resultAddress(h.config, response.WorkflowID)
	replyLater(w, r, func(w http.ResponseWriter, r *http.Request) {
		run, err := h.waiter.Wait(r.Context(), response.WorkflowID, wait)
		if errors.Is(err, repositories.ErrWorkflowNotFound) {
			run, err = notStarted(response.SchemaID, response.WorkflowID), nil
		}
		if err != nil {
			writeWaitError(w, r, err)
			return
		}
		result := runResult(run, address)
		response.Status, response.Output, response.Error, response.ResultURL = result.Status, result.Output, result.Error, result.ResultURL
		status := http.StatusOK
		if !run.Answered() {
			status = http.StatusAccepted
			w.Header().Set("Location", address)
		}
		_ = writeJSON(w, status, response)
	})
	return nil
}

// sendDeduplicated answers a request whose idempotency key already started a workflow.
func (h *TriggerWorkflowHandler) sendDeduplicated(w http.ResponseWriter, r *http.Request, schemaID, workflowID string, wait time.Duration) error {
	return h.reply(w, r, wait, dtos.TriggerWorkflowResponse{
		SchemaID:     schemaID,
		WorkflowID:   workflowID,
		Code:         "OK",
		Deduplicated: true,
	})
}

// sendNotAccepted answers a request for a new execution that was not accepted.
func (h *Handler) sendNotAccepted(w http.ResponseWriter, schemaID string, err error) error {
	switch {
	case errors.Is(err, services.ErrSchemaDisabled):
		return h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{
			Message: fmt.Sprintf("workflow %s is turned off and starts nothing new", schemaID),
			Code:    WorkflowDisabled, Fields: []string{"schemaID"},
		})
	case errors.Is(err, repositories.ErrGraphNotFound):
		return h.SendNotFound(w, fmt.Sprintf("schema %s not found", schemaID), []string{"schemaID"})
	default:
		return h.SendInternalError(w, err)
	}
}

// startAccepted tells the workflow supervisor to start a workflow that is already saved. When the
// message cannot be sent, the claim sweep or the recovery starts the workflow (ADR-0018).
func (h *Handler) startAccepted(schemaID string, id workflow.ID, input map[string]any, environment string) {
	msg := messaging.NewTriggerWorkflowWithInputAndEnvMessage(schemaID, id, input, environment)
	if err := h.Send(WorkflowSupervisorName, msg); err != nil {
		h.Log().Error("workflow %s is saved but could not be started now: %s", id, err)
	}
}
