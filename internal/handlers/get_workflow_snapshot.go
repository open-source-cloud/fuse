package handlers

import (
	"fmt"
	"net/http"
	"strconv"

	"ergo.services/ergo/gen"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"

	"github.com/open-source-cloud/fuse/internal/repositories"
)

type (
	// GetWorkflowSnapshotHandler is the handler for GET /v1/workflows/{workflowID}/snapshot
	GetWorkflowSnapshotHandler struct {
		Handler
		workflowRepo repositories.WorkflowRepository
		journalRepo  repositories.JournalRepository
		// turn lets one snapshot with data be made at a time. The workers of the pool share it.
		turn chan struct{}
	}
	// GetWorkflowSnapshotHandlerFactory is a factory for creating GetWorkflowSnapshotHandler actors
	GetWorkflowSnapshotHandlerFactory HandlerFactory[*GetWorkflowSnapshotHandler]
)

const (
	// GetWorkflowSnapshotHandlerName is the name of the GetWorkflowSnapshotHandler actor
	GetWorkflowSnapshotHandlerName = "get_workflow_snapshot_handler"
	// GetWorkflowSnapshotHandlerPoolName is the name of the GetWorkflowSnapshotHandler pool
	GetWorkflowSnapshotHandlerPoolName = "get_workflow_snapshot_handler_pool"
)

// NewGetWorkflowSnapshotHandlerFactory creates a new GetWorkflowSnapshotHandlerFactory
func NewGetWorkflowSnapshotHandlerFactory(
	workflowRepo repositories.WorkflowRepository,
	journalRepo repositories.JournalRepository,
) *GetWorkflowSnapshotHandlerFactory {
	turn := make(chan struct{}, 1)
	return &GetWorkflowSnapshotHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &GetWorkflowSnapshotHandler{
				workflowRepo: workflowRepo,
				journalRepo:  journalRepo,
				turn:         turn,
			}
		},
	}
}

// HandleGet handles GET /v1/workflows/{workflowID}/snapshot
// @Summary Get workflow execution snapshot
// @Description Returns the execution snapshot of a workflow, built from its journal. With data=false it has no inputs and outputs, which is much lighter for a large run
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Param data query bool false "Include the inputs and outputs (default true)"
// @Success 200 {object} internalworkflow.ExecutionSnapshot
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/snapshot [get]
func (h *GetWorkflowSnapshotHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	withData := true
	if value, qErr := h.GetQueryParam(r, "data"); qErr == nil {
		if withData, err = strconv.ParseBool(value); err != nil {
			return h.SendBadRequest(w, fmt.Errorf("data must be true or false, got %q", value), []string{"data"})
		}
	}
	if !withData {
		return h.sendWithoutData(w, workflowID)
	}

	// All the data of a run goes into memory. A client that gives up and asks again must not add up
	// copies of it, so a request waits for its turn and leaves when nobody waits for the answer.
	select {
	case h.turn <- struct{}{}:
		defer func() { <-h.turn }()
	case <-r.Context().Done():
		return nil
	}
	if r.Context().Err() != nil {
		return nil
	}

	// Check if workflow exists
	wf, err := h.workflowRepo.Get(workflowID)
	if err != nil {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}

	entries, loadErr := h.journalRepo.LoadAll(workflowID)
	if loadErr != nil {
		return h.SendInternalError(w, loadErr)
	}

	snap := internalworkflow.BuildExecutionSnapshot(
		workflowID,
		wf.Graph().ID(),
		wf.State(),
		entries,
		wf.AggregatedOutputSnapshot(),
	)

	return h.SendJSON(w, http.StatusOK, snap)
}

// sendWithoutData reads neither the output of the workflow nor the payloads of its steps.
func (h *GetWorkflowSnapshotHandler) sendWithoutData(w http.ResponseWriter, workflowID string) error {
	found, err := h.workflowRepo.FindExecutions(repositories.ExecutionListFilter{WorkflowID: workflowID, Size: 1})
	if err != nil {
		return h.SendInternalError(w, err)
	}
	if len(found.Items) == 0 {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}
	run := found.Items[0]
	entries, err := h.journalRepo.LoadSteps(workflowID)
	if err != nil {
		return h.SendInternalError(w, err)
	}

	snap := internalworkflow.BuildExecutionSnapshot(workflowID, run.SchemaID, internalworkflow.State(run.State), entries, map[string]any{})
	snap.DataOmitted = true
	if run.Error != "" {
		snap.Error = &run.Error
	}
	return h.SendJSON(w, http.StatusOK, snap)
}
