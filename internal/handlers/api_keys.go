package handlers

import (
	"errors"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// APIKeysHandlerName is the name of the API keys collection handler.
	APIKeysHandlerName = "api_keys_handler"
	// APIKeysHandlerPoolName is the name of the API keys collection handler pool.
	APIKeysHandlerPoolName = "api_keys_handler_pool"
)

type (
	// APIKeysHandlerFactory is the factory for the API keys collection handler.
	APIKeysHandlerFactory HandlerFactory[*APIKeysHandler]

	// APIKeysHandler handles the API keys collection endpoint.
	APIKeysHandler struct {
		Handler
		apiKeyService services.APIKeyService
	}
)

// NewAPIKeysHandler creates a new API keys collection handler factory.
func NewAPIKeysHandler(apiKeyService services.APIKeyService) *APIKeysHandlerFactory {
	return &APIKeysHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &APIKeysHandler{apiKeyService: apiKeyService}
		},
	}
}

// HandleGet lists API keys (GET /v1/api-keys)
// @Summary List API keys
// @Description List API keys without their secrets. Requires the admin scope.
// @Tags api-keys
// @Produce json
// @Success 200 {object} dtos.APIKeyListResponse
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/api-keys [get]
func (h *APIKeysHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received list api keys request from: %v remoteAddr: %s", from, r.RemoteAddr)

	keys, err := h.apiKeyService.List()
	if err != nil {
		return h.SendInternalError(w, err)
	}
	items := make([]dtos.APIKeyDTO, len(keys))
	for i, key := range keys {
		items[i] = dtos.ToAPIKeyDTO(key)
	}
	return h.SendJSON(w, http.StatusOK, dtos.APIKeyListResponse{Items: items})
}

// HandlePost creates an API key (POST /v1/api-keys)
// @Summary Create API key
// @Description Create an API key. The plaintext key is returned once and cannot be read again. Scopes: read, write (implies read), admin (implies write), worker (takes the steps of the given packages and sends their results, nothing else). Requires the admin scope.
// @Tags api-keys
// @Accept json
// @Produce json
// @Param apiKey body dtos.CreateAPIKeyRequest true "API key"
// @Success 201 {object} dtos.CreateAPIKeyResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/api-keys [post]
func (h *APIKeysHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received create api key request from: %v remoteAddr: %s", from, r.RemoteAddr)

	var req dtos.CreateAPIKeyRequest
	if err := h.BindJSON(w, r, &req); err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	if req.Name == "" {
		return h.SendBadRequest(w, errNameRequired, []string{"name"})
	}
	scopes, err := auth.ParseScopes(req.Scopes)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"scopes"})
	}

	plaintext, key, err := h.apiKeyService.Create(req.Name, scopes, req.ExpiresAt, req.Packages...)
	if errors.Is(err, auth.ErrWorkerPackages) {
		return h.SendBadRequest(w, err, []string{"packages"})
	}
	if err != nil {
		return h.SendInternalError(w, err)
	}
	h.Log().Info("created api key %s (%s)", key.ID, key.Name)
	return h.SendJSON(w, http.StatusCreated, dtos.CreateAPIKeyResponse{APIKeyDTO: dtos.ToAPIKeyDTO(key), Key: plaintext})
}
