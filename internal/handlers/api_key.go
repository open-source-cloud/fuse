package handlers

import (
	"errors"
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// APIKeyHandlerName is the name of the single API key handler.
	APIKeyHandlerName = "api_key_handler"
	// APIKeyHandlerPoolName is the name of the single API key handler pool.
	APIKeyHandlerPoolName = "api_key_handler_pool" //nolint:gosec // G101 false positive: pool name, not a secret
)

var errNameRequired = errors.New("name is required")

type (
	// APIKeyHandlerFactory is the factory for the single API key handler.
	APIKeyHandlerFactory HandlerFactory[*APIKeyHandler]

	// APIKeyHandler handles a single API key.
	APIKeyHandler struct {
		Handler
		apiKeyService services.APIKeyService
	}
)

// NewAPIKeyHandler creates a new single API key handler factory.
func NewAPIKeyHandler(apiKeyService services.APIKeyService) *APIKeyHandlerFactory {
	return &APIKeyHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &APIKeyHandler{apiKeyService: apiKeyService}
		},
	}
}

// HandleGet returns an API key without its secret (GET /v1/api-keys/{id})
// @Summary Get API key
// @Description Get an API key without its secret. Requires the admin scope.
// @Tags api-keys
// @Produce json
// @Param id path string true "API key id"
// @Success 200 {object} dtos.APIKeyDTO
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/api-keys/{id} [get]
func (h *APIKeyHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received get api key request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, "id")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"id"})
	}
	key, err := h.apiKeyService.Get(id)
	if err != nil {
		if errors.Is(err, repositories.ErrAPIKeyNotFound) {
			return h.SendNotFound(w, fmt.Sprintf("api key %s not found", id), []string{"id"})
		}
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToAPIKeyDTO(key))
}

// HandleDelete revokes an API key (DELETE /v1/api-keys/{id})
// @Summary Revoke API key
// @Description Revoke an API key. Requests with it fail from the next request on. Requires the admin scope.
// @Tags api-keys
// @Param id path string true "API key id"
// @Success 204 "No Content"
// @Failure 401 {object} dtos.ErrorResponse
// @Failure 403 {object} dtos.ErrorResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/api-keys/{id} [delete]
func (h *APIKeyHandler) HandleDelete(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received revoke api key request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, "id")
	if err != nil {
		return h.SendBadRequest(w, err, []string{"id"})
	}
	if err := h.apiKeyService.Revoke(id); err != nil {
		if errors.Is(err, repositories.ErrAPIKeyNotFound) {
			return h.SendNotFound(w, fmt.Sprintf("api key %s not found", id), []string{"id"})
		}
		return h.SendInternalError(w, err)
	}
	h.Log().Info("revoked api key %s", id)
	return h.SendJSON(w, http.StatusNoContent, nil)
}
