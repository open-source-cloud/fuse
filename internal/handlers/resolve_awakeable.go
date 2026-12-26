package handlers

import (
	"errors"
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// ResolveAwakeableHandler is the handler for the resolve awakeable endpoint
	ResolveAwakeableHandler struct {
		Handler
		awakeableRepo repositories.AwakeableRepository
		signalStore   repositories.SignalRepository
	}
	// ResolveAwakeableHandlerFactory is a factory for creating ResolveAwakeableHandler actors
	ResolveAwakeableHandlerFactory HandlerFactory[*ResolveAwakeableHandler]
)

const (
	// ResolveAwakeableHandlerName is the name of the ResolveAwakeableHandler actor
	ResolveAwakeableHandlerName = "resolve_awakeable_handler"
	// ResolveAwakeableHandlerPoolName is the name of the ResolveAwakeableHandler pool
	ResolveAwakeableHandlerPoolName = "resolve_awakeable_handler_pool"
)

// NewResolveAwakeableHandlerFactory creates a new ResolveAwakeableHandlerFactory
func NewResolveAwakeableHandlerFactory(awakeableRepo repositories.AwakeableRepository, signalStore repositories.SignalRepository) *ResolveAwakeableHandlerFactory {
	return &ResolveAwakeableHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ResolveAwakeableHandler{
				awakeableRepo: awakeableRepo,
				signalStore:   signalStore,
			}
		},
	}
}

// HandlePost handles the resolve awakeable endpoint (POST /v1/awakeables/{awakeableID}/resolve)
// @Summary Resolve awakeable
// @Description Completes a pending awakeable with payload data and resumes the workflow. Data that the filter of the
// @Description wait does not accept is refused, and the wait goes on
// @Tags workflows
// @Accept json
// @Produce json
// @Param awakeableID path string true "Awakeable ID"
// @Param request body dtos.ResolveAwakeableRequest true "Resolution payload"
// @Success 200 {object} dtos.ResolveAwakeableResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/awakeables/{awakeableID}/resolve [post]
func (h *ResolveAwakeableHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	awakeableID, err := h.GetPathParam(r, "awakeableID")
	if err != nil {
		return h.SendBadRequest(w, err, EmptyFields)
	}

	var req dtos.ResolveAwakeableRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}

	awakeable, err := h.awakeableRepo.FindByID(awakeableID)
	if err != nil {
		return h.SendNotFound(w, "awakeable not found", EmptyFields)
	}

	if awakeable.Status != internalworkflow.AwakeablePending {
		return h.SendBadRequest(w, fmt.Errorf("awakeable is not pending: %s", awakeable.Status), EmptyFields)
	}

	if err := awakeable.Accepts(req.Data); err != nil {
		return h.SendBadRequest(w, err, []string{"data"})
	}

	if err := h.awakeableRepo.Resolve(awakeableID, req.Data, ""); err != nil {
		if errors.Is(err, repositories.ErrAwakeableNotFound) {
			return h.SendBadRequest(w, errors.New("awakeable is not pending"), EmptyFields)
		}
		return h.SendInternalError(w, err)
	}

	// Send resolution message to the workflow handler
	if err := services.NewAwakeableResolver(h.awakeableRepo, h.signalStore).Tell(h, awakeable, req.Data); err != nil {
		h.Log().Error("failed to deliver awakeable resolved signal: %s", err)
	}

	return h.SendJSON(w, http.StatusOK, dtos.ResolveAwakeableResponse{
		WorkflowID:  awakeable.WorkflowID.String(),
		AwakeableID: awakeableID,
		Status:      "resolved",
	})
}
