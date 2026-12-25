package handlers

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DisableSchemaHandlerName is the name of the handler that turns a workflow off.
	DisableSchemaHandlerName = "disable_schema_handler"
	// DisableSchemaHandlerPoolName is the name of its pool.
	DisableSchemaHandlerPoolName = "disable_schema_handler_pool"
	// EnableSchemaHandlerName is the name of the handler that turns a workflow on.
	EnableSchemaHandlerName = "enable_schema_handler"
	// EnableSchemaHandlerPoolName is the name of its pool.
	EnableSchemaHandlerPoolName = "enable_schema_handler_pool"
)

type (
	schemaSwitchHandler struct {
		Handler
		graphs       services.GraphService
		schemaSwitch services.SchemaSwitch
		telegram     services.TelegramWebhookSync
	}

	// DisableSchemaHandlerFactory is the factory for DisableSchemaHandler.
	DisableSchemaHandlerFactory HandlerFactory[*DisableSchemaHandler]
	// DisableSchemaHandler turns a workflow off.
	DisableSchemaHandler struct{ schemaSwitchHandler }

	// EnableSchemaHandlerFactory is the factory for EnableSchemaHandler.
	EnableSchemaHandlerFactory HandlerFactory[*EnableSchemaHandler]
	// EnableSchemaHandler turns a workflow on.
	EnableSchemaHandler struct{ schemaSwitchHandler }
)

// NewDisableSchemaHandlerFactory creates a DisableSchemaHandlerFactory.
func NewDisableSchemaHandlerFactory(graphs services.GraphService, schemaSwitch services.SchemaSwitch, telegram services.TelegramWebhookSync) *DisableSchemaHandlerFactory {
	return &DisableSchemaHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &DisableSchemaHandler{schemaSwitchHandler{graphs: graphs, schemaSwitch: schemaSwitch, telegram: telegram}}
	}}
}

// NewEnableSchemaHandlerFactory creates an EnableSchemaHandlerFactory.
func NewEnableSchemaHandlerFactory(graphs services.GraphService, schemaSwitch services.SchemaSwitch, telegram services.TelegramWebhookSync) *EnableSchemaHandlerFactory {
	return &EnableSchemaHandlerFactory{Factory: func() gen.ProcessBehavior {
		return &EnableSchemaHandler{schemaSwitchHandler{graphs: graphs, schemaSwitch: schemaSwitch, telegram: telegram}}
	}}
}

// HandlePost turns a workflow off (POST /v1/schemas/{schemaID}/disable)
// @Summary Turn a workflow off
// @Description Starts nothing new, whatever the trigger, until the workflow is enabled. Executions that started go on.
// @Description Disabling twice changes nothing
// @Tags schemas
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param request body dtos.DisableSchemaRequest false "Optional reason"
// @Success 200 {object} dtos.SchemaStateResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/disable [post]
func (h *DisableSchemaHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.DisableSchemaRequest
	if err := h.BindJSON(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	return h.change(w, r, func(schemaID string) (*services.SchemaState, error) {
		return h.schemaSwitch.Disable(schemaID, req.Reason)
	})
}

// HandlePost turns a workflow on (POST /v1/schemas/{schemaID}/enable)
// @Summary Turn a workflow on
// @Description Starts new executions again. A schedule goes on from now, without the times that passed
// @Tags schemas
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Success 200 {object} dtos.SchemaStateResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/enable [post]
func (h *EnableSchemaHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return h.change(w, r, h.schemaSwitch.Enable)
}

func (h *schemaSwitchHandler) change(w http.ResponseWriter, r *http.Request, change func(schemaID string) (*services.SchemaState, error)) error {
	schemaID := schemaIDOf(r)
	before := activeTrigger(h.graphs, schemaID)
	state, err := change(schemaID)
	if err != nil {
		return h.sendSwitchError(w, schemaID, err)
	}
	h.Log().Info("workflow schema %s is enabled: %t", schemaID, state.Disabled == nil)
	h.wakeScheduler()
	return h.SendJSON(w, http.StatusOK, dtos.SchemaStateResponse{
		SchemaID: schemaID, SchemaStateDTO: dtos.ToSchemaState(state.Disabled), UsedBy: state.UsedBy,
		TelegramWebhook: syncTelegramWebhook(r.Context(), h.telegram, before, activeTrigger(h.graphs, schemaID)),
	})
}

func (h *Handler) sendSwitchError(w http.ResponseWriter, schemaID string, err error) error {
	switch {
	case errors.Is(err, repositories.ErrGraphNotFound):
		return h.SendNotFound(w, fmt.Sprintf("schema %s not found", schemaID), []string{"schemaID"})
	case errors.Is(err, services.ErrInvalidDisableReason):
		return h.SendBadRequest(w, err, []string{"reason"})
	default:
		return h.SendInternalError(w, err)
	}
}
