package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/runwait"
)

type (
	// GetWorkflowResultHandler is the handler for the result of an execution
	GetWorkflowResultHandler struct {
		Handler
		config *config.Config
		waiter *runwait.Waiter
	}
	// GetWorkflowResultHandlerFactory is a factory for creating GetWorkflowResultHandler actors
	GetWorkflowResultHandlerFactory HandlerFactory[*GetWorkflowResultHandler]
)

const (
	// GetWorkflowResultHandlerName is the name of the GetWorkflowResultHandler actor
	GetWorkflowResultHandlerName = "get_workflow_result_handler"
	// GetWorkflowResultHandlerPoolName is the name of the GetWorkflowResultHandler pool
	GetWorkflowResultHandlerPoolName = "get_workflow_result_handler_pool"
)

// NewGetWorkflowResultHandlerFactory creates a new GetWorkflowResultHandlerFactory
func NewGetWorkflowResultHandlerFactory(cfg *config.Config, waiter *runwait.Waiter) *GetWorkflowResultHandlerFactory {
	return &GetWorkflowResultHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &GetWorkflowResultHandler{config: cfg, waiter: waiter}
		},
	}
}

// HandleGet handles the workflow result endpoint (GET /v1/workflows/{workflowID}/result)
// @Summary Get the result of a workflow
// @Description Returns the output or the error of an execution that ended. With wait, the reply comes
// @Description when the execution ends or the wait is over, whichever is first. The wait is capped by
// @Description SYNC_MAX_WAIT, and is cut short for an execution that waits for a person, an event or a
// @Description long sleep. While there is no result the status is 202.
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param wait query string false "How long to wait for the result, such as 10s"
// @Success 200 {object} dtos.WorkflowResultResponse
// @Success 202 {object} dtos.WorkflowResultResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/result [get]
func (h *GetWorkflowResultHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}
	wait, err := parseWait(r.URL.Query().Get("wait"))
	if err != nil {
		return h.SendBadRequest(w, err, []string{"wait"})
	}
	address := resultAddress(h.config, workflowID)
	replyLater(w, r, func(w http.ResponseWriter, r *http.Request) {
		run, err := h.waiter.Wait(r.Context(), workflowID, wait)
		if err != nil {
			writeWaitError(w, r, err)
			return
		}
		status := http.StatusOK
		if !run.Answered() {
			status = http.StatusAccepted
		}
		_ = writeJSON(w, status, runResult(run, address))
	})
	return nil
}
