package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataModelVersionsHandlerName is the name of the data model versions handler
	DataModelVersionsHandlerName = "data_model_versions_handler"
	// DataModelVersionsHandlerPoolName is the name of the data model versions handler pool
	DataModelVersionsHandlerPoolName = "data_model_versions_handler_pool"
)

type (
	// DataModelVersionsHandlerFactory is the factory for the data model versions handler
	DataModelVersionsHandlerFactory HandlerFactory[*DataModelVersionsHandler]

	// DataModelVersionsHandler lists the versions of a data model
	DataModelVersionsHandler struct {
		Handler
		service services.DataModelService
	}
)

// NewDataModelVersionsHandler creates a new data model versions handler factory
func NewDataModelVersionsHandler(service services.DataModelService) *DataModelVersionsHandlerFactory {
	return &DataModelVersionsHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataModelVersionsHandler{service: service}
		},
	}
}

// HandleGet handles GET /v1/data-models/{modelID}/versions
// @Summary List the versions of a data model
// @Description Lists the versions, newest first, without the schemas
// @Tags data-models
// @Produce json
// @Param modelID path string true "Data model name"
// @Success 200 {object} dtos.DataModelListResponse
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models/{modelID}/versions [get]
func (h *DataModelVersionsHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received list data model versions request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, dataModelPathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	}
	models, err := h.service.ListVersions(id)
	if err != nil {
		return h.sendDataModelError(w, id, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToDataModelListResponse(models))
}
