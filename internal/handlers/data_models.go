package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataModelsHandlerName is the name of the data model list handler
	DataModelsHandlerName = "data_models_handler"
	// DataModelsHandlerPoolName is the name of the data model list handler pool
	DataModelsHandlerPoolName = "data_models_handler_pool"
)

type (
	// DataModelsHandlerFactory is the factory for the data model list handler
	DataModelsHandlerFactory HandlerFactory[*DataModelsHandler]

	// DataModelsHandler lists the data models
	DataModelsHandler struct {
		Handler
		service services.DataModelService
	}
)

// NewDataModelsHandler creates a new data model list handler factory
func NewDataModelsHandler(service services.DataModelService) *DataModelsHandlerFactory {
	return &DataModelsHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataModelsHandler{service: service}
		},
	}
}

// HandleGet handles GET /v1/data-models
// @Summary List data models
// @Description Lists the latest version of every data model, without the schemas
// @Tags data-models
// @Produce json
// @Success 200 {object} dtos.DataModelListResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models [get]
func (h *DataModelsHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received list data models request from: %v remoteAddr: %s", from, r.RemoteAddr)

	models, err := h.service.List()
	if err != nil {
		return h.SendInternalError(w, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToDataModelListResponse(models))
}
