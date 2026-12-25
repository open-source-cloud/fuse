package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/go-playground/validator/v10"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

type (
	// WorkflowSchemaHandler is the handler for the WorkflowSchemaHandler endpoint
	WorkflowSchemaHandler struct {
		Handler
		graphService services.GraphService
		schemaSwitch services.SchemaSwitch
		telegram     services.TelegramWebhookSync
	}
	// WorkflowSchemaHandlerFactory is a factory for creating WorkflowSchemaHandler actors
	WorkflowSchemaHandlerFactory HandlerFactory[*WorkflowSchemaHandler]
)

const (
	// WorkflowSchemaHandlerName is the name of the WorkflowSchemaHandler actor
	WorkflowSchemaHandlerName = "workflow_schema_handler"
	// WorkflowSchemaHandlerPoolName is the name of the WorkflowSchemaHandler pool
	WorkflowSchemaHandlerPoolName = "workflow_schema_handler_pool"
)

// maxVersionComment is how many characters the databases keep of the comment of a version.
const maxVersionComment = 1024

// UpsertSchemaBody is the JSON body for PUT /v1/schemas/{schemaID}. Aliased for swag (package workflow exists in both internal/workflow and pkg/workflow).
type UpsertSchemaBody = workflow.GraphSchema

// NewWorkflowSchemaHandlerFactory creates a new WorkflowSchemaHandlerFactory
func NewWorkflowSchemaHandlerFactory(graphService services.GraphService, schemaSwitch services.SchemaSwitch, telegram services.TelegramWebhookSync) *WorkflowSchemaHandlerFactory {
	return &WorkflowSchemaHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowSchemaHandler{
				graphService: graphService,
				schemaSwitch: schemaSwitch,
				telegram:     telegram,
			}
		},
	}
}

// HandlePut handles the UpsertWorkflowSchema http endpoint -- PUT /v1/schemas/{schemaID}
// @Summary Upsert workflow schema
// @Description Create or update a workflow schema
// @Tags schemas
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param schema body UpsertSchemaBody true "Workflow Schema"
// @Param comment query string false "Comment of the new version, up to 1024 characters"
// @Success 200 {object} dtos.UpsertSchemaResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID} [put]
func (h *WorkflowSchemaHandler) HandlePut(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received upsert workflow schema request from: %v remoteAddr: %s", from, r.RemoteAddr)

	schemaID, err := h.GetPathParam(r, "schemaID")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"schemaID is required"})
	}

	comment := r.URL.Query().Get("comment")
	if utf8.RuneCountInString(comment) > maxVersionComment {
		return h.SendBadRequest(w, fmt.Errorf("comment is longer than %d characters", maxVersionComment), []string{"comment"})
	}

	h.Log().Debug("upserting workflow schema: from %v, schemaID %v", from, schemaID)

	rawJSON, err := io.ReadAll(r.Body)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	schema, err := workflow.NewGraphSchemaFromJSON(rawJSON)
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	before := activeTrigger(h.graphService, schemaID)
	if _, err := h.graphService.UpsertWithComment(schemaID, schema, comment); err != nil {
		if errors.As(err, &validator.ValidationErrors{}) {
			return h.SendValidationErr(w, err)
		}
		if errors.Is(err, repositories.ErrGraphNotFound) {
			return h.SendNotFound(w, fmt.Sprintf("schema %s not found", schemaID), EmptyFields)
		}
		if isInvalidSchema(err) {
			return h.SendBadRequest(w, err, EmptyFields)
		}
		return h.SendInternalError(w, err)
	}

	h.Log().Info("upserted workflow schema: from %v, schemaID %v", from, schemaID)

	return h.SendJSON(w, http.StatusOK, dtos.UpsertSchemaResponse{
		SchemaID:        schemaID,
		TelegramWebhook: syncTelegramWebhook(r.Context(), h.telegram, before, activeTrigger(h.graphService, schemaID)),
	})
}

// isInvalidSchema reports whether a save failed because of what the schema says, so the caller
// can fix it, and not because of the engine.
func isInvalidSchema(err error) bool {
	return workflow.IsStaticInputError(err) ||
		errors.Is(err, workflow.ErrInvalidFailureNotify) ||
		errors.Is(err, workflow.ErrInvalidUndo) ||
		errors.Is(err, workflow.ErrInvalidRunEndNotify) ||
		errors.Is(err, workflow.ErrInvalidA2A) ||
		errors.Is(err, workflow.ErrInvalidContract) ||
		errors.Is(err, workflow.ErrInvalidScheduleInput) ||
		errors.Is(err, workflow.ErrInvalidChat) ||
		errors.Is(err, workflow.ErrInvalidQueueing) ||
		errors.Is(err, workflow.ErrInvalidRunMetadata) ||
		errors.Is(err, workflow.ErrInvalidFunctionFormat) ||
		errors.Is(err, packages.ErrLoadedPackageNotFound) ||
		errors.Is(err, packages.ErrLoadedFunctionNotFound)
}

// telegramSyncTimeout bounds the Bot API calls made while answering a schema save.
const telegramSyncTimeout = 15 * time.Second

// activeTrigger returns the trigger of the schema's active version, or nil when there is none or the
// schema is turned off.
func activeTrigger(gs services.GraphService, schemaID string) *workflow.TriggerConfig {
	g, err := gs.FindByID(schemaID)
	if err != nil || g == nil || g.Disabled() != nil {
		return nil
	}
	return g.Schema().TriggerConfig
}

// syncTelegramWebhook sets or deletes a Telegram bot's webhook after the trigger changed
// (issue #158). The result goes on the response; the save itself already succeeded.
func syncTelegramWebhook(ctx context.Context, sync services.TelegramWebhookSync, before, after *workflow.TriggerConfig) *dtos.TelegramWebhookResult {
	if sync == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, telegramSyncTimeout)
	defer cancel()
	return sync.Sync(ctx, before, after)
}

// HandleGet returns the graph schema to the client -- GET /schemas/:schemaId
// @Summary Get workflow schema
// @Description Retrieve a workflow schema by ID
// @Tags schemas
// @Accept json
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Success 200 {object} UpsertSchemaBody
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID} [get]
func (h *WorkflowSchemaHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received get workflow schema request: from %v, remoteAddr %v", from, r.RemoteAddr)

	schemaID, err := h.GetPathParam(r, "schemaID")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"schemaID"})
	}

	h.Log().Debug("fetching workflow schema: from %v, schemaID %v", from, schemaID)

	graph, err := h.graphService.FindByID(schemaID)
	if err != nil {
		if errors.Is(err, repositories.ErrGraphNotFound) {
			return h.SendNotFound(w, fmt.Sprintf("schema %s not found", schemaID), EmptyFields)
		}
		if errors.As(err, &validator.ValidationErrors{}) {
			return h.SendValidationErr(w, err)
		}
		return h.SendInternalError(w, err)
	}

	h.Log().Debug("schema found: from %v, schemaID %v", from, schemaID)

	return h.SendJSON(w, http.StatusOK, graph.Schema())
}

// HandleDelete deletes a workflow -- DELETE /v1/schemas/{schemaID}
// @Summary Delete a workflow
// @Description The workflow starts nothing new and is not listed any more. Executions that started go on, and
// @Description past ones keep their history and can be replayed. A workflow that others start is only deleted
// @Description with force. Saving a schema with the same id later brings it back as its next version.
// @Tags schemas
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param force query bool false "Delete it even if other workflows start it"
// @Success 200 {object} dtos.DeleteSchemaResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID} [delete]
func (h *WorkflowSchemaHandler) HandleDelete(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	schemaID := schemaIDOf(r)
	force := false
	if value := r.URL.Query().Get("force"); value != "" {
		var err error
		if force, err = strconv.ParseBool(value); err != nil {
			return h.SendBadRequest(w, errors.New("force must be true or false"), []string{"force"})
		}
	}
	before := activeTrigger(h.graphService, schemaID)
	err := h.schemaSwitch.Delete(schemaID, force)
	var inUse *services.SchemaInUseError
	if errors.As(err, &inUse) {
		return h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{
			Message: inUse.Error() + "; delete it with force=true to do it anyway",
			Code:    WorkflowInUse, Fields: inUse.UsedBy,
		})
	}
	if err != nil {
		return h.sendSwitchError(w, schemaID, err)
	}
	h.Log().Info("deleted workflow schema %s", schemaID)
	h.wakeScheduler()
	return h.SendJSON(w, http.StatusOK, dtos.DeleteSchemaResponse{
		SchemaID: schemaID, TelegramWebhook: syncTelegramWebhook(r.Context(), h.telegram, before, nil),
	})
}
