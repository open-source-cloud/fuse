package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// ListAwakeablesHandler is the handler for listing what a workflow is waiting on
	ListAwakeablesHandler struct {
		Handler
		workflowRepo  repositories.WorkflowRepository
		awakeableRepo repositories.AwakeableRepository
		journalRepo   repositories.JournalRepository
		agents        agents.Store
	}
	// ListAwakeablesHandlerFactory is a factory for creating ListAwakeablesHandler actors
	ListAwakeablesHandlerFactory HandlerFactory[*ListAwakeablesHandler]
)

const (
	// ListAwakeablesHandlerName is the name of the ListAwakeablesHandler actor
	ListAwakeablesHandlerName = "list_awakeables_handler"
	// ListAwakeablesHandlerPoolName is the name of the ListAwakeablesHandler pool
	ListAwakeablesHandlerPoolName = "list_awakeables_handler_pool"
)

// NewListAwakeablesHandlerFactory creates a new ListAwakeablesHandlerFactory
func NewListAwakeablesHandlerFactory(
	workflowRepo repositories.WorkflowRepository,
	awakeableRepo repositories.AwakeableRepository,
	journalRepo repositories.JournalRepository,
	agentRepo repositories.AgentRepository,
) *ListAwakeablesHandlerFactory {
	return &ListAwakeablesHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ListAwakeablesHandler{
				workflowRepo:  workflowRepo,
				awakeableRepo: awakeableRepo,
				journalRepo:   journalRepo,
				agents:        agentRepo,
			}
		},
	}
}

// HandleGet handles the list awakeables endpoint (GET /v1/workflows/{workflowID}/awakeables)
// @Summary List pending awakeables
// @Description Lists what a workflow is waiting on, oldest first, with the ID needed to resolve each awakeable
// @Tags workflows
// @Produce json
// @Param workflowID path string true "Workflow ID"
// @Success 200 {object} dtos.AwakeableListResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/workflows/{workflowID}/awakeables [get]
func (h *ListAwakeablesHandler) HandleGet(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	workflowID, err := h.GetPathParam(r, "workflowID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	wf, err := h.workflowRepo.Get(workflowID)
	if errors.Is(err, repositories.ErrWorkflowNotFound) {
		return h.SendNotFound(w, "workflow not found", EmptyFields)
	}
	if err != nil {
		return h.SendInternalError(w, err)
	}

	items, err := h.pendingAwakeables(wf)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.AwakeableListResponse{Items: items})
}

func (h *ListAwakeablesHandler) pendingAwakeables(wf *workflow.Workflow) ([]dtos.AwakeableDTO, error) {
	items := []dtos.AwakeableDTO{}
	// A workflow that failed on another branch leaves its wait pending, but nobody would answer it.
	if wf.State().IsTerminal() {
		return items, nil
	}
	pending, err := h.awakeableRepo.FindPending(wf.ID().String())
	if err != nil || len(pending) == 0 {
		return items, err
	}
	entries, err := h.journalRepo.LoadAll(wf.ID().String())
	if err != nil {
		return nil, err
	}
	nodeIDs := make(map[string]string)
	for _, entry := range entries {
		if entry.Type == workflow.JournalStepStarted {
			nodeIDs[entry.ExecID] = entry.FunctionNodeID
		}
	}

	for _, awakeable := range pending {
		item := dtos.AwakeableDTO{
			AwakeableID: awakeable.ID,
			WorkflowID:  awakeable.WorkflowID.String(),
			NodeID:      nodeIDs[awakeable.ExecID.String()],
			ExecID:      awakeable.ExecID.String(),
			CreatedAt:   awakeable.CreatedAt,
			Key:         awakeable.Key,
			Filter:      awakeable.Filter,
		}
		if awakeable.Timeout > 0 {
			deadline := awakeable.DeadlineAt
			item.DeadlineAt = &deadline
		}
		if item.NodeID == "" {
			if item.Confirm, err = h.question(awakeable); err != nil {
				return nil, err
			}
		}
		items = append(items, item)
	}
	return items, nil
}

// question returns what an agent asks with this awakeable, or nil when it is another kind of wait.
func (h *ListAwakeablesHandler) question(awakeable *workflow.Awakeable) (map[string]any, error) {
	wait, err := h.agents.FindWait(context.Background(), awakeable.WorkflowID, awakeable.ExecID)
	if errors.Is(err, agents.ErrWaitNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var input map[string]any
	if err := json.Unmarshal(wait.Input, &input); err != nil {
		return nil, err
	}
	asks, _ := input[ai.ConfirmKey].(map[string]any)
	return asks, nil
}
