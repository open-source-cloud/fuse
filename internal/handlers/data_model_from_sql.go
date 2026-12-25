package handlers

import (
	"context"
	"net/http"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataModelFromSQLHandlerName is the name of the data model from SQL handler
	DataModelFromSQLHandlerName = "data_model_from_sql_handler"
	// DataModelFromSQLHandlerPoolName is the name of the data model from SQL handler pool
	DataModelFromSQLHandlerPoolName = "data_model_from_sql_handler_pool"
)

type (
	// DataModelFromSQLHandlerFactory is the factory for the data model from SQL handler
	DataModelFromSQLHandlerFactory HandlerFactory[*DataModelFromSQLHandler]

	// DataModelFromSQLHandler makes a data model from the columns of a table or query
	DataModelFromSQLHandler struct {
		Handler
		service            services.DataModelService
		defaultEnvironment string
	}
)

// NewDataModelFromSQLHandler creates a new data model from SQL handler factory
func NewDataModelFromSQLHandler(service services.DataModelService, cfg *config.Config) *DataModelFromSQLHandlerFactory {
	return &DataModelFromSQLHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataModelFromSQLHandler{service: service, defaultEnvironment: cfg.Environment}
		},
	}
}

// describeSQLTimeout is how long the customer database has to answer.
const describeSQLTimeout = 30 * time.Second

// HandlePost handles POST /v1/data-models/{modelID}/from-sql
// @Summary Create a data model from SQL
// @Description Reads the columns of a table, or of a query's result, on Postgres or MySQL and saves the JSON Schema of one row as the next version of the data model. The connection string comes from a stored credential or secret.
// @Tags data-models
// @Accept json
// @Produce json
// @Param modelID path string true "Data model name"
// @Param request body dtos.DataModelFromSQLRequest true "Database and table or query"
// @Success 200 {object} dtos.SaveDataModelResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-models/{modelID}/from-sql [post]
func (h *DataModelFromSQLHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received data model from sql request from: %v remoteAddr: %s", from, r.RemoteAddr)

	id, err := h.GetPathParam(r, dataModelPathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataModelPathParam})
	}
	var req dtos.DataModelFromSQLRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxDataModelBytes)
	if bindErr := h.BindJSON(w, r, &req); bindErr != nil {
		return h.SendBadRequest(w, bindErr, []string{"body"})
	}
	if req.Environment == "" {
		req.Environment = h.defaultEnvironment
	}
	ctx, cancel := context.WithTimeout(r.Context(), describeSQLTimeout)
	defer cancel()
	model, created, err := h.service.FromSQL(ctx, id, services.DataModelFromSQL(req))
	if err != nil {
		return h.sendDataModelError(w, id, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.SaveDataModelResponse{Created: created, Model: dtos.ToDataModelDTO(model)})
}
