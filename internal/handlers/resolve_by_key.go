package handlers

import (
	"errors"
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

type (
	// ResolveByKeyHandler is the handler for the endpoint that resolves awakeables by their key
	ResolveByKeyHandler struct {
		Handler
		resolver           *services.AwakeableResolver
		environments       services.EnvironmentService
		defaultEnvironment string
	}
	// ResolveByKeyHandlerFactory is a factory for creating ResolveByKeyHandler actors
	ResolveByKeyHandlerFactory HandlerFactory[*ResolveByKeyHandler]
)

const (
	// ResolveByKeyHandlerName is the name of the ResolveByKeyHandler actor
	ResolveByKeyHandlerName = "resolve_by_key_handler"
	// ResolveByKeyHandlerPoolName is the name of the ResolveByKeyHandler pool
	ResolveByKeyHandlerPoolName = "resolve_by_key_handler_pool"
	// maxAnswerKey is the longest idempotency key of an answer
	maxAnswerKey = 200
)

// NewResolveByKeyHandlerFactory creates a new ResolveByKeyHandlerFactory
func NewResolveByKeyHandlerFactory(
	awakeableRepo repositories.AwakeableRepository, signalStore repositories.SignalRepository,
	environments services.EnvironmentService, cfg *config.Config,
) *ResolveByKeyHandlerFactory {
	return &ResolveByKeyHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &ResolveByKeyHandler{
				resolver:           services.NewAwakeableResolver(awakeableRepo, signalStore),
				environments:       environments,
				defaultEnvironment: cfg.Environment,
			}
		},
	}
}

// HandlePost handles the resolve by key endpoint (POST /v1/awakeables/resolve)
// @Summary Resolve awakeables by key
// @Description Resumes the workflow that waits for a key and accepts the data. Of several, the one that began to wait
// @Description last, or every one with all. A 404 means that no workflow waits for it
// @Tags workflows
// @Accept json
// @Produce json
// @Param request body dtos.ResolveByKeyRequest true "Key and data"
// @Success 200 {object} dtos.ResolveByKeyResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/awakeables/resolve [post]
func (h *ResolveByKeyHandler) HandlePost(_ gen.PID, w http.ResponseWriter, r *http.Request) error {
	var req dtos.ResolveByKeyRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	key, err := internalworkflow.WaitKey(req.Key)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"key"})
	}
	environment := req.Environment
	if environment == "" {
		environment = h.defaultEnvironment
	}
	if !h.environments.IsValid(environment) {
		return h.SendBadRequest(w, fmt.Errorf("unknown environment %q", environment), []string{"environment"})
	}
	answer := services.Answer{Environment: environment, Key: key, Data: req.Data, All: req.All}
	if req.IdempotencyKey != "" {
		if len(req.IdempotencyKey) > maxAnswerKey {
			return h.SendBadRequest(w, fmt.Errorf("idempotencyKey is longer than %d bytes", maxAnswerKey), []string{"idempotencyKey"})
		}
		answer.From = "api:" + req.IdempotencyKey
	}

	answered, err := h.resolver.Answer(h, answer)
	if err != nil {
		return h.SendInternalError(w, err)
	}
	if len(answered) == 0 {
		return h.SendNotFound(w, errNobodyWaits.Error(), []string{"key"})
	}
	items := make([]dtos.ResolveAwakeableResponse, len(answered))
	for i, awakeable := range answered {
		items[i] = dtos.ResolveAwakeableResponse{WorkflowID: awakeable.WorkflowID.String(), AwakeableID: awakeable.ID, Status: "resolved"}
	}
	return h.SendJSON(w, http.StatusOK, dtos.ResolveByKeyResponse{Items: items})
}

var errNobodyWaits = errors.New("no workflow waits for this key and accepts this data")
