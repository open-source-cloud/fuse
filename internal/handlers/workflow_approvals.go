package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
)

type (
	// WorkflowApprovalsHandler lists the human approvals of a workflow
	WorkflowApprovalsHandler struct {
		Handler
		workflows repositories.WorkflowRepository
		approvals repositories.ApprovalRepository
	}
	// WorkflowApprovalsHandlerFactory is a factory for creating WorkflowApprovalsHandler actors
	WorkflowApprovalsHandlerFactory HandlerFactory[*WorkflowApprovalsHandler]
)

const (
	// WorkflowApprovalsHandlerName is the name of the WorkflowApprovalsHandler actor
	WorkflowApprovalsHandlerName = "workflow_approvals_handler"
	// WorkflowApprovalsHandlerPoolName is the name of the WorkflowApprovalsHandler pool
	WorkflowApprovalsHandlerPoolName = "workflow_approvals_handler_pool"
)

// NewWorkflowApprovalsHandlerFactory creates a new WorkflowApprovalsHandlerFactory
func NewWorkflowApprovalsHandlerFactory(
	workflows repositories.WorkflowRepository,
	approvals repositories.ApprovalRepository,
) *WorkflowApprovalsHandlerFactory {
	return &WorkflowApprovalsHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowApprovalsHandler{workflows: workflows, approvals: approvals}
		},
	}
}

// HandleGet lists the approvals of a workflow (GET /v1/workflows/{workflowID}/approvals)
// @Summary List workflow approvals
// @Description Returns the human approvals a workflow asked for, oldest first. The links sent to people are never returned.
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Success 200 {object} dtos.ApprovalListResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/approvals [get]
func (h *WorkflowApprovalsHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	if !h.workflows.Exists(workflowID) {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}
	approvals, err := h.approvals.FindByWorkflow(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToApprovalListResponse(approvals))
}
