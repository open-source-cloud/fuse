package handlers

import (
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// GetWorkflowHandler is the handler for the get workflow endpoint
	GetWorkflowHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
		replayRepo   repositories.ReplayRepository
		failures     repositories.FailureRepository
		debounces    repositories.DebounceRepository
		ends         repositories.RunEndRepository
		spent        repositories.SpendRepository
	}
	// GetWorkflowHandlerFactory is a factory for creating GetWorkflowHandler actors
	GetWorkflowHandlerFactory HandlerFactory[*GetWorkflowHandler]
)

const (
	// GetWorkflowHandlerName is the name of the GetWorkflowHandler actor
	GetWorkflowHandlerName = "get_workflow_handler"
	// GetWorkflowHandlerPoolName is the name of the GetWorkflowHandler pool
	GetWorkflowHandlerPoolName = "get_workflow_handler_pool"
)

// NewGetWorkflowHandlerFactory creates a new GetWorkflowHandlerFactory
func NewGetWorkflowHandlerFactory(
	workflowRepo repositories.WorkflowRepository,
	replayRepo repositories.ReplayRepository,
	failures repositories.FailureRepository,
	debounces repositories.DebounceRepository,
	ends repositories.RunEndRepository,
	spent repositories.SpendRepository,
) *GetWorkflowHandlerFactory {
	return &GetWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &GetWorkflowHandler{
				workflowRepo: workflowRepo,
				replayRepo:   replayRepo,
				failures:     failures,
				debounces:    debounces,
				ends:         ends,
				spent:        spent,
			}
		},
	}
}

// HandleGet handles the get workflow endpoint (GET /v1/workflows/{workflowID})
// @Summary Get workflow status
// @Description Returns the current status of a workflow
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Success 200 {object} dtos.GetWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID} [get]
func (h *GetWorkflowHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	wf, err := h.workflowRepo.Get(workflowID)
	if err != nil {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}

	replayOf, err := h.replayRepo.FindSource(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}

	metadata, err := h.workflowRepo.FindRunMetadata(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}

	resp := dtos.GetWorkflowResponse{WorkflowID: workflowID, Status: wf.State().String(), ReplayOf: replayOf, Metadata: metadata}
	if wf.State() == internalworkflow.StateError {
		f, findErr := h.failures.FindByWorkflow(workflowID)
		if findErr != nil && !errors.Is(findErr, repositories.ErrFailureNotFound) {
			return h.SendInternalError(w, findErr)
		}
		resp.FailureNotices = dtos.ToFailureNotices(f)
	}
	if wf.State() == internalworkflow.StateCancelled {
		if resp.JoinedInto, err = h.debounces.JoinedInto(workflowID); err != nil {
			return h.SendInternalError(w, err)
		}
	}
	ends, err := h.ends.FindByWorkflow(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	resp.EndNotices = dtos.ToEndNotices(ends)
	amount, err := h.spent.RunSpend(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	if amount != (spend.Amount{}) {
		spent := dtos.ToAISpendAmount(amount)
		resp.AISpend = &spent
	}
	return h.SendJSON(w, http.StatusOK, resp)
}
