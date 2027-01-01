package handlers

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/strutil"
)

type (
	// ListExecutionsHandler handles GET /v1/schemas/{schemaID}/executions
	ListExecutionsHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
	}
	// ListExecutionsHandlerFactory is a factory for creating ListExecutionsHandler actors
	ListExecutionsHandlerFactory HandlerFactory[*ListExecutionsHandler]
)

const (
	// ListExecutionsHandlerName is the name of the ListExecutionsHandler actor
	ListExecutionsHandlerName = "list_executions_handler"
	// ListExecutionsHandlerPoolName is the name of the ListExecutionsHandler pool
	ListExecutionsHandlerPoolName = "list_executions_handler_pool"
)

// NewListExecutionsHandlerFactory creates a new ListExecutionsHandlerFactory
func NewListExecutionsHandlerFactory(workflowRepo repositories.WorkflowRepository) *ListExecutionsHandlerFactory {
	return &ListExecutionsHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ListExecutionsHandler{
				workflowRepo: workflowRepo,
			}
		},
	}
}

// HandleGet handles GET /v1/schemas/{schemaID}/executions
// @Summary List workflow executions for a schema
// @Description Returns a paginated list of workflow executions filtered by status and time range
// @Tags schemas
// @Produce json
// @Param schemaID path string true "Schema ID"
// @Param page query int false "Page number (default: 1)"
// @Param size query int false "Page size (default: 20, max: 100)"
// @Param status query string false "Filter by workflow state (e.g. finished, error, running)"
// @Param from query string false "Filter by created_at >= (RFC3339 format)"
// @Param to query string false "Filter by created_at <= (RFC3339 format)"
// @Param environment query string false "Only executions of this environment"
// @Param error query string false "Only failed executions whose error has this text"
// @Param parentId query string false "Only executions that this workflow ID started, as sub-workflows or by asking another agent"
// @Param meta.NAME query string false "Only executions with this value of runMetadata, for example meta.client=acme. More than one must all match"
// @Success 200 {object} object "Paginated list with items, total, page, size, lastPage"
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/schemas/{schemaID}/executions [get]
func (h *ListExecutionsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	schemaID, err := h.GetPathParam(r, "schemaID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	return sendExecutions(&h.Handler, w, r, h.workflowRepo, schemaID)
}

// sendExecutions answers a list request with one page of executions. An empty schemaID lists the
// executions of every schema.
func sendExecutions(h *Handler, w http.ResponseWriter, r *http.Request, repo repositories.WorkflowRepository, schemaID string) error {
	q := r.URL.Query()

	filter := repositories.ExecutionListFilter{
		SchemaID:    schemaID,
		ParentID:    q.Get("parentId"),
		Status:      q.Get("status"),
		Environment: q.Get("environment"),
		Error:       q.Get("error"),
	}
	filter.Page, filter.Size = executionPage(q)

	if filter.Status != "" && !internalworkflow.State(filter.Status).IsValid() {
		return h.SendBadRequest(w, fmt.Errorf("unknown status %q", filter.Status),
			[]string{"status must be untriggered, running, sleeping, finished, error or cancelled"})
	}

	var err error
	if filter.From, err = queryTime(q, "from"); err != nil {
		return h.SendBadRequest(w, err, []string{"from must be in RFC3339 format"})
	}
	if filter.To, err = queryTime(q, "to"); err != nil {
		return h.SendBadRequest(w, err, []string{"to must be in RFC3339 format"})
	}

	if filter.Metadata, err = queryMetadata(q); err != nil {
		return h.SendBadRequest(w, err, []string{"meta.NAME must name a value of runMetadata, once"})
	}

	result, err := repo.FindExecutions(filter)
	if err != nil {
		return h.SendInternalError(w, err)
	}

	return h.SendJSON(w, http.StatusOK, result)
}

// metadataPrefix starts the query parameters that filter by a value of runMetadata.
const metadataPrefix = "meta."

// queryMetadata reads the parameters meta.NAME=value.
func queryMetadata(q url.Values) (map[string]string, error) {
	wanted := make(map[string]string)
	for key, values := range q {
		name, isMetadata := strings.CutPrefix(key, metadataPrefix)
		if !isMetadata {
			continue
		}
		if !internalworkflow.IsRunMetadataName(name) || len(values) != 1 {
			return nil, fmt.Errorf("invalid filter %q", key)
		}
		// A longer value was cut when it was saved.
		wanted[name] = strutil.FirstRunes(strings.TrimSpace(values[0]), internalworkflow.MaxRunMetadataValue)
	}
	return wanted, nil
}

// executionPage reads page and size, with defaults for what is missing or out of range.
func executionPage(q url.Values) (page, size int) {
	page, _ = strconv.Atoi(q.Get("page"))
	size, _ = strconv.Atoi(q.Get("size"))
	if size < 1 {
		size = 20
	}
	return max(page, 1), min(size, 100)
}

// queryTime reads an RFC3339 query parameter. A missing one is the zero time.
func queryTime(q url.Values, key string) (time.Time, error) {
	value := q.Get(key)
	if value == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339, value)
}
