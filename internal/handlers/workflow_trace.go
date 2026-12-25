package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// WorkflowTraceHandler is the handler for the workflow trace endpoint
	WorkflowTraceHandler struct {
		Handler
		traceRepo    repositories.TraceRepository
		workflowRepo repositories.WorkflowRepository
		journalRepo  repositories.JournalRepository
	}
	// WorkflowTraceHandlerFactory is a factory for creating WorkflowTraceHandler actors
	WorkflowTraceHandlerFactory HandlerFactory[*WorkflowTraceHandler]
)

const (
	// WorkflowTraceHandlerName is the name of the WorkflowTraceHandler actor
	WorkflowTraceHandlerName = "workflow_trace_handler"
	// WorkflowTraceHandlerPoolName is the name of the WorkflowTraceHandler pool
	WorkflowTraceHandlerPoolName = "workflow_trace_handler_pool"
)

// NewWorkflowTraceHandlerFactory creates a new WorkflowTraceHandlerFactory
func NewWorkflowTraceHandlerFactory(
	traceRepo repositories.TraceRepository,
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
) *WorkflowTraceHandlerFactory {
	return &WorkflowTraceHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &WorkflowTraceHandler{
				traceRepo:    traceRepo,
				workflowRepo: workflowRepo,
				journalRepo:  journalRepo,
			}
		},
	}
}

// HandleGet handles the get workflow trace endpoint (GET /v1/workflows/{workflowID}/trace)
// @Summary Get workflow execution trace
// @Description Returns the trace of a workflow execution. While it has not ended, the trace has the steps so far
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Success 200 {object} workflow.ExecutionTrace
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/trace [get]
func (h *WorkflowTraceHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	// The trace is saved at the end. After a retry it is the one of the earlier end until the next.
	wf, err := h.workflowRepo.Get(workflowID)
	if err == nil && !wf.State().IsTerminal() {
		entries, err := h.journalRepo.LoadAll(workflowID)
		if err != nil {
			return h.SendInternalError(w, err)
		}
		return h.SendJSON(w, http.StatusOK, workflow.BuildLiveTrace(workflowID, wf.Graph().ID(), wf.State(), entries))
	}

	trace, err := h.traceRepo.FindByWorkflowID(workflowID)
	if err != nil {
		return h.SendNotFound(w, "trace not found", EmptyFields)
	}

	return h.SendJSON(w, http.StatusOK, trace)
}
