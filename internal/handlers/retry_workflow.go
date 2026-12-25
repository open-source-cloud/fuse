package handlers

import (
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/google/uuid"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/messaging"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// RetryWorkflowHandler handles POST /v1/workflows/{workflowID}/retry
	RetryWorkflowHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
		journalRepo  repositories.JournalRepository
		acceptor     services.WorkflowAcceptor
	}
	// RetryWorkflowHandlerFactory is a factory for creating RetryWorkflowHandler actors
	RetryWorkflowHandlerFactory HandlerFactory[*RetryWorkflowHandler]
)

const (
	// RetryWorkflowHandlerName is the name of the RetryWorkflowHandler actor
	RetryWorkflowHandlerName = "retry_workflow_handler"
	// RetryWorkflowHandlerPoolName is the name of the RetryWorkflowHandler pool
	RetryWorkflowHandlerPoolName = "retry_workflow_handler_pool"
)

// NewRetryWorkflowHandlerFactory creates a new RetryWorkflowHandlerFactory
func NewRetryWorkflowHandlerFactory(
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
	acceptor services.WorkflowAcceptor,
) *RetryWorkflowHandlerFactory {
	return &RetryWorkflowHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &RetryWorkflowHandler{
				workflowRepo: workflowRepo,
				journalRepo:  journalRepo,
				acceptor:     acceptor,
			}
		},
	}
}

// HandlePost handles POST /v1/workflows/{workflowID}/retry
// @Summary Retry a workflow
// @Description Retry a workflow from scratch (new workflow with the same input and environment) or from the last failed node.
// @Tags workflows
// @Accept json
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param request body dtos.RetryWorkflowRequest false "Retry strategy and optional exec ID"
// @Success 202 {object} dtos.RetryWorkflowResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/retry [post]
func (h *RetryWorkflowHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	var req dtos.RetryWorkflowRequest
	_ = h.BindJSON(w, r, &req) // all fields optional

	wf, getErr := h.workflowRepo.Get(workflowID)
	if getErr != nil {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}

	strategy := req.Strategy
	if strategy == "" {
		strategy = "from-failed"
	}

	switch strategy {
	case "from-scratch":
		return h.retryFromScratch(w, wf)
	case "from-failed":
		return h.retryFromFailed(w, workflowID, wf, req.ExecID)
	default:
		return h.SendBadRequest(w, nil, []string{"strategy must be 'from-scratch' or 'from-failed'"})
	}
}

func (h *RetryWorkflowHandler) retryFromScratch(w http.ResponseWriter, wf *internalworkflow.Workflow) error {
	entries, err := h.journalRepo.LoadAll(wf.ID().String())
	if err != nil {
		return h.SendInternalError(w, err)
	}
	input, started := internalworkflow.TriggerInput(entries)
	// The saved input comes first, because a replay can start at a later step, which has its own input.
	// A workflow whose input was refused ended without a first step, and has only the saved one.
	accepted, saved := internalworkflow.AcceptedInput(entries)
	if saved {
		input = accepted
	}
	if !started && (!saved || !wf.State().IsTerminal()) {
		return h.SendBadRequest(w, errors.New("workflow has not started yet, so there is nothing to retry"), EmptyFields)
	}

	newWfID := workflow.ID(uuid.New().String())
	if err := h.acceptor.Accept(wf.Graph().ID(), newWfID, input, wf.Environment()); err != nil {
		return h.sendNotAccepted(w, wf.Graph().ID(), err)
	}
	h.startAccepted(wf.Graph().ID(), newWfID, input, wf.Environment())

	return h.SendJSON(w, http.StatusAccepted, dtos.RetryWorkflowResponse{
		OriginalWorkflowID: wf.ID().String(),
		NewWorkflowID:      newWfID.String(),
		Status:             "accepted",
	})
}

func (h *RetryWorkflowHandler) retryFromFailed(w http.ResponseWriter, workflowID string, wf *internalworkflow.Workflow, execID string) error {
	if wf.State() != internalworkflow.StateError {
		return h.SendBadRequest(w, nil, []string{"workflow must be in error state for from-failed retry"})
	}
	if undone, err := h.refuseUndone(w, h.journalRepo, workflowID); undone || err != nil {
		return err
	}

	// If no execID provided, auto-discover the last failed exec
	if execID == "" {
		failed, findErr := h.journalRepo.FindFailed(workflowID)
		if findErr != nil {
			return h.SendInternalError(w, findErr)
		}
		if len(failed) == 0 {
			return h.SendBadRequest(w, nil, []string{"no failed executions found in workflow"})
		}
		execID = failed[len(failed)-1].ExecID
	}

	retryMsg := messaging.NewRetryNodeMessage(workflow.ID(workflowID), workflow.ExecID(execID))
	if err := h.Send(WorkflowSupervisorName, retryMsg); err != nil {
		return h.SendInternalError(w, err)
	}

	return h.SendJSON(w, http.StatusAccepted, dtos.RetryWorkflowResponse{
		OriginalWorkflowID: workflowID,
		Status:             "accepted",
	})
}
