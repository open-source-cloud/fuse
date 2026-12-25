package handlers

import (
	"io"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// ValidateSchemaHandlerName is the actor name for validating a workflow schema.
	ValidateSchemaHandlerName = "validate_schema_handler"
	// ValidateSchemaHandlerPoolName is the worker pool for ValidateSchemaHandler.
	ValidateSchemaHandlerPoolName = "validate_schema_handler_pool"
)

type (
	// ValidateSchemaHandlerFactory creates ValidateSchemaHandler actors.
	ValidateSchemaHandlerFactory HandlerFactory[*ValidateSchemaHandler]
	// ValidateSchemaHandler serves POST /v1/schemas/{schemaID}/validate.
	ValidateSchemaHandler struct {
		Handler
		graphService services.GraphService
	}
)

// NewValidateSchemaHandlerFactory builds a factory for ValidateSchemaHandler.
func NewValidateSchemaHandlerFactory(graphService services.GraphService) *ValidateSchemaHandlerFactory {
	return &ValidateSchemaHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ValidateSchemaHandler{graphService: graphService}
		},
	}
}

// HandlePost handles POST /v1/schemas/{schemaID}/validate.
// @Summary Validate workflow schema
// @Description Check a workflow schema without saving it. Returns every problem at once: errors make a save fail, warnings are accepted by a save but the workflow will not run as written.
// @Tags schemas
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param schema body UpsertSchemaBody true "Workflow Schema"
// @Success 200 {object} dtos.ValidateSchemaResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/validate [post]
func (h *ValidateSchemaHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	schemaID, err := h.GetPathParam(r, "schemaID")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"schemaID"})
	}
	h.Log().Debug("validating workflow schema: from %v, schemaID %v", from, schemaID)

	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	problems, err := h.graphService.ValidateSchema(schemaID, raw)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.NewValidateSchemaResponse(schemaID, problems))
}
