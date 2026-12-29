package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

type (
	// ListWorkflowsHandler handles GET /v1/workflows
	ListWorkflowsHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
	}
	// ListWorkflowsHandlerFactory is a factory for creating ListWorkflowsHandler actors
	ListWorkflowsHandlerFactory HandlerFactory[*ListWorkflowsHandler]
)

const (
	// ListWorkflowsHandlerName is the name of the ListWorkflowsHandler actor
	ListWorkflowsHandlerName = "list_workflows_handler"
	// ListWorkflowsHandlerPoolName is the name of the ListWorkflowsHandler pool
	ListWorkflowsHandlerPoolName = "list_workflows_handler_pool"
)

// NewListWorkflowsHandlerFactory creates a new ListWorkflowsHandlerFactory
func NewListWorkflowsHandlerFactory(workflowRepo repositories.WorkflowRepository) *ListWorkflowsHandlerFactory {
	return &ListWorkflowsHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ListWorkflowsHandler{
				workflowRepo: workflowRepo,
			}
		},
	}
}

// HandleGet handles GET /v1/workflows
// @Summary List workflow executions
// @Description Returns a paginated list of the workflow executions of every schema, newest first
// @Tags workflows
// @Produce json
// @Param schemaId query string false "Only executions of this schema"
// @Param status query string false "Filter by workflow state: untriggered, running, sleeping, finished, error or cancelled"
// @Param from query string false "Filter by created_at >= (RFC3339 format)"
// @Param to query string false "Filter by created_at <= (RFC3339 format)"
// @Param environment query string false "Only executions of this environment"
// @Param error query string false "Only failed executions whose error has this text"
// @Param parentId query string false "Only executions that this workflow ID started, as sub-workflows or by asking another agent"
// @Param meta.NAME query string false "Only executions with this value of runMetadata, for example meta.client=acme. More than one must all match"
// @Param page query int false "Page number (default: 1)"
// @Param size query int false "Page size (default: 20, max: 100)"
// @Success 200 {object} object "Paginated list with items, total, page, size, lastPage"
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows [get]
func (h *ListWorkflowsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	return sendExecutions(&h.Handler, w, r, h.workflowRepo, r.URL.Query().Get("schemaId"))
}
