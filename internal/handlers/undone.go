package handlers

import (
	"net/http"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

// refuseUndone answers a retry of a workflow that undid its steps (ADR-0095), and reports whether it
// did. The step that failed cannot go on from work that is no longer there.
func (h *Handler) refuseUndone(w http.ResponseWriter, journal repositories.JournalRepository, workflowID string) (bool, error) {
	entries, err := journal.LoadAll(workflowID)
	if err != nil {
		return true, h.SendInternalError(w, err)
	}
	if !internalworkflow.WasUndone(entries) {
		return false, nil
	}
	return true, h.SendJSON(w, http.StatusConflict, dtos.ErrorResponse{
		Message: internalworkflow.ErrUndone.Error(),
		Code:    WorkflowUndone,
		Fields:  EmptyFields,
	})
}
