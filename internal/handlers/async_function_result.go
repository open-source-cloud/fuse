// Package handlers HTTP Fiber handles
package handlers

import (
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

type (
	// AsyncFunctionHandler Fiber http handler
	AsyncFunctionHandler struct {
		Handler
		signalStore repositories.SignalRepository
		approvals   repositories.ApprovalRepository
	}
	// AsyncFunctionResultHandlerFactory is a factory for creating AsyncFunctionHandler actors
	AsyncFunctionResultHandlerFactory HandlerFactory[*AsyncFunctionHandler]
)

const (
	// AsyncFunctionResultHandlerName is the name of the AsyncFunctionResultHandler actor
	AsyncFunctionResultHandlerName = "async_function_result_handler"
	// AsyncFunctionResultHandlerPoolName is the name of the AsyncFunctionResultHandler pool
	AsyncFunctionResultHandlerPoolName = "async_function_result_handler_pool"
)

// NewAsyncFunctionResultHandlerFactory creates a new AsyncFunctionResultHandlerFactory
func NewAsyncFunctionResultHandlerFactory(
	signalStore repositories.SignalRepository,
	approvals repositories.ApprovalRepository,
) *AsyncFunctionResultHandlerFactory {
	return &AsyncFunctionResultHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &AsyncFunctionHandler{signalStore: signalStore, approvals: approvals}
		},
	}
}

// HandlePost handles the http AsyncFunctionResult endpoint (POST /v1/workflows/{workflowID}/execs/{execID})
// @Summary Submit async function result
// @Description Submit the result of an async function execution
// @Tags workflows
// @Accept json
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param execID path string true "Execution ID"
// @Param result body dtos.AsyncFunctionRequest true "Function Result"
// @Success 200 {object} dtos.AsyncFunctionResultResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 409 {object} dtos.ErrorResponse "The step waits for a person's approval"
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/execs/{execID} [post]
func (h *AsyncFunctionHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received async functionRequestData result from: %v remoteAddr: %s", from, r.RemoteAddr)

	strWorkflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"workflowID"})
	}
	workflowID := workflow.ID(strWorkflowID)

	strExecID, err := h.GetPathParam(r, "execID")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"execID"})
	}
	execID := workflow.ExecID(strExecID)

	var req dtos.AsyncFunctionRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}

	// Only a person's link answers an approval, not whoever holds an API key (ADR-0046).
	if _, err := h.approvals.FindByExec(strWorkflowID, strExecID); err == nil {
		return h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{
			Message: "this step waits for a person's approval and can only be answered with their link",
			Code:    ApprovalRequired,
			Fields:  EmptyFields,
		})
	} else if !errors.Is(err, repositories.ErrApprovalNotFound) {
		return h.SendInternalError(w, err)
	}

	sig, err := signals.NewAsyncResult(workflowID, execID, req.Result)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	outcome, err := deliverSignal(h, h.signalStore, sig)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	if outcome == signalDuplicate {
		h.Log().Info("async result for workflow %s exec %s was already accepted", workflowID, execID)
	}

	return h.SendJSON(w, http.StatusOK, dtos.AsyncFunctionResultResponse{
		WorkflowID: workflowID.String(),
		ExecID:     execID.String(),
		Code:       "OK",
	})
}
