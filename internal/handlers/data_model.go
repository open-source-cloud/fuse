package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataModelHandlerName is the name of the data model handler
	DataModelHandlerName = "data_model_handler"
	// DataModelHandlerPoolName is the name of the data model handler pool
	DataModelHandlerPoolName = "data_model_handler_pool"
)

type (
	// DataModelHandlerFactory is the factory for the data model handler
	DataModelHandlerFactory HandlerFactory[*DataModelHandler]

	// DataModelHandler reads, saves and deletes a data model
	DataModelHandler struct {
		Handler
		service services.DataModelService
	}
)

// NewDataModelHandler creates a new data model handler factory
func NewDataModelHandler(service services.DataModelService) *DataModelHandlerFactory {
	return &DataModelHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataModelHandler{service: service}
		},
	}
}

// dataModelPathParam is the route variable with the name of the model.
const dataModelPathParam = "modelID"

// maxDataModelBytes caps a request body. The schema itself has a lower limit.
const maxDataModelBytes = 2 << 20

// HandleGet handles GET /v1/data-models/{modelID}
// @Summary Get a data model
// @Description Returns a data model with its JSON Schema: the latest version, or the one named as in customer@2
// @Tags data-models
// @Produce json
// @Param modelID path string true "Data model name, with an optional @version"
// @Success 200 {object} dtos.DataModelDTO
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models/{modelID} [get]
func (h *DataModelHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received get data model request from: %v remoteAddr: %s", from, r.RemoteAddr)

	reference, err := h.GetPathParam(r, dataModelPathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	}
	model, err := h.service.Get(reference)
	if err != nil {
		return h.sendDataModelError(w, reference, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToDataModelDTO(model))
}

// HandlePut handles PUT /v1/data-models/{modelID}
// @Summary Save a data model
// @Description Saves the JSON Schema in the body as the next version. A schema equal to the latest version makes no new one.
// @Tags data-models
// @Accept json
// @Produce json
// @Param modelID path string true "Data model name"
// @Param schema body object true "JSON Schema"
// @Success 200 {object} dtos.SaveDataModelResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models/{modelID} [put]
func (h *DataModelHandler) HandlePut(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received save data model request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, dataModelPathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	}
	var schema json.RawMessage
	r.Body = http.MaxBytesReader(w, r.Body, maxDataModelBytes)
	if bindErr := h.BindJSON(w, r, &schema); bindErr != nil {
		return h.SendBadRequest(w, bindErr, []string{"body"})
	}
	model, created, err := h.service.Save(id, schema)
	if err != nil {
		return h.sendDataModelError(w, id, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.SaveDataModelResponse{Created: created, Model: dtos.ToDataModelDTO(model)})
}

// HandleDelete handles DELETE /v1/data-models/{modelID}
// @Summary Delete a data model
// @Description Deletes a data model with all its versions. Workflows that use it fail from then on.
// @Tags data-models
// @Param modelID path string true "Data model name"
// @Success 204 "No Content"
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models/{modelID} [delete]
func (h *DataModelHandler) HandleDelete(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received delete data model request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, dataModelPathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	}
	if err := h.service.Delete(id); err != nil {
		return h.sendDataModelError(w, id, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// sendDataModelError answers with the status that fits an error of the data model service. A $ref to
// a model that does not exist is a bad schema, not a missing resource, so that is checked first.
func (h *Handler) sendDataModelError(w http.ResponseWriter, reference string, err error) error {
	switch {
	case errors.Is(err, datamodel.ErrInvalidSchema):
		return h.SendBadRequest(w, err, []string{"schema"})
	case errors.Is(err, datamodel.ErrInvalidReference):
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	case errors.Is(err, services.ErrDataModelConnection):
		return h.SendBadRequest(w, err, []string{"credential", "secret"})
	case errors.Is(err, services.ErrDescribeSQL):
		return h.SendBadRequest(w, err, []string{"table", "sql"})
	case errors.Is(err, datamodel.ErrNotFound):
		return h.SendNotFound(w, fmt.Sprintf("data model %s not found", reference), []string{dataModelPathParam})
	}
	return h.SendInternalError(w, err)
}
