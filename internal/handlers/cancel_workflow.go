package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// CancelWorkflowHandler is the handler for the cancel workflow endpoint
	CancelWorkflowHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
	}
	// CancelWorkflowHandlerFactory is a factory for creating CancelWorkflowHandler actors
	CancelWorkflowHandlerFactory HandlerFactory[*CancelWorkflowHandler]
)

const (
	// CancelWorkflowHandlerName is the name of the CancelWorkflowHandler actor
	CancelWorkflowHandlerName = "cancel_workflow_handler"
	// CancelWorkflowHandlerPoolName is the name of the CancelWorkflowHandler pool
	CancelWorkflowHandlerPoolName = "cancel_workflow_handler_pool"
)

// NewCancelWorkflowHandlerFactory creates a new CancelWorkflowHandlerFactory
func NewCancelWorkflowHandlerFactory(workflowRepo repositories.WorkflowRepository) *CancelWorkflowHandlerFactory {
	return &CancelWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &CancelWorkflowHandler{workflowRepo: workflowRepo}
		},
	}
}

// HandlePost handles the cancel workflow endpoint (POST /v1/workflows/{workflowID}/cancel)
// @Summary Cancel workflow execution
// @Description Requests cancellation of a workflow instance that has not ended. Cancelling a cancelled one changes nothing. Steps with an undo are undone first, and the instance is running until then, unless skipUndo is set.
// @Tags workflows
// @Accept json
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param request body dtos.CancelWorkflowRequest false "Optional reason, and whether to skip the undo"
// @Success 200 {object} dtos.CancelWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/cancel [post]
func (h *CancelWorkflowHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	var req dtos.CancelWorkflowRequest
	_ = h.BindJSON(w, r, &req) // reason is optional

	wf, err := h.workflowRepo.Get(workflowID)
	if errors.Is(err, repositories.ErrWorkflowNotFound) {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}
	if err != nil {
		return h.SendInternalError(w, err)
	}
	if state := wf.State(); state.IsTerminal() && state != internalworkflow.StateCancelled {
		return h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{
			Message: fmt.Sprintf("the workflow already ended in state %s and cannot be cancelled", state),
			Code:    WorkflowEnded,
			Fields:  EmptyFields,
		})
	}

	cancelMsg := messaging.NewCancelWorkflowMessage(workflow.ID(workflowID), req.Reason)
	if req.SkipUndo {
		cancelMsg = messaging.NewCancelWithoutUndoMessage(workflow.ID(workflowID), req.Reason)
	}
	if err := h.Send(WorkflowSupervisorName, cancelMsg); err != nil {
		return h.SendInternalError(w, err)
	}

	return h.SendJSON(w, http.StatusOK, dtos.CancelWorkflowResponse{
		WorkflowID:  workflowID,
		Status:      "cancelled",
		CancelledAt: time.Now().Format(time.RFC3339),
	})
}
