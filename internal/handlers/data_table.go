package handlers

import (
	"errors"
	"fmt"
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataTableHandlerName is the name of the data table handler
	DataTableHandlerName = "data_table_handler"
	// DataTableHandlerPoolName is the name of the data table handler pool
	DataTableHandlerPoolName = "data_table_handler_pool"
)

type (
	// DataTableHandlerFactory is the factory for the data table handler
	DataTableHandlerFactory HandlerFactory[*DataTableHandler]

	// DataTableHandler is the data table handler
	DataTableHandler struct {
		Handler
		service services.DataTableService
	}
)

// NewDataTableHandler creates a new data table handler factory
func NewDataTableHandler(service services.DataTableService) *DataTableHandlerFactory {
	return &DataTableHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataTableHandler{service: service}
		},
	}
}

const (
	// dataTablePathParam is the route variable with the name of the data table.
	dataTablePathParam = "table"
	// maxDataTableBytes caps the body of a data table or of a query.
	maxDataTableBytes = 1 << 20

	// InvalidQuery is the error code for a filter, sort or page that cannot be used
	InvalidQuery = "INVALID_QUERY"
	// DataTableSetup is the error code for a data table that has to be set up again
	DataTableSetup = "DATA_TABLE_SETUP"
	// DatabaseError is the error code for a customer database that failed or took too long
	DatabaseError = "DATABASE_ERROR"
)

// HandleGet handles GET /v1/data-tables/{table}
// @Summary Get a data table
// @Description Returns where a data table is and the data model of its rows
// @Tags data-tables
// @Produce json
// @Param table path string true "Data table name"
// @Success 200 {object} dtos.DataTableDTO
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-tables/{table} [get]
func (h *DataTableHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Info("received get data table request from: %v remoteAddr: %s", from, r.RemoteAddr)

	name, err := h.GetPathParam(r, dataTablePathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataTablePathParam})
	}
	table, err := h.service.Get(name)
	if err != nil {
		return h.sendDataTableError(w, name, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToDataTableDTO(table))
}

// HandlePut handles PUT /v1/data-tables/{table}
// @Summary Save a data table
// @Description Says that a table of a customer database may be queried, or replaces what was said before. The connection string comes from a stored credential or secret. The table itself is not made or changed.
// @Tags data-tables
// @Accept json
// @Produce json
// @Param table path string true "Data table name"
// @Param request body dtos.DataTableRequest true "Data model, table and connection"
// @Success 200 {object} dtos.DataTableDTO
// @Failure 400 {object} dtos.BadRequestError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-tables/{table} [put]
func (h *DataTableHandler) HandlePut(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Info("received save data table request from: %v remoteAddr: %s", from, r.RemoteAddr)

	name, err := h.GetPathParam(r, dataTablePathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataTablePathParam})
	}
	var req dtos.DataTableRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxDataTableBytes)
	if bindErr := h.BindJSON(w, r, &req); bindErr != nil {
		return h.SendBadRequest(w, bindErr, []string{"body"})
	}
	table := &datamodel.DataTable{
		Name: name, DataModel: req.DataModel, Table: req.Table, Key: req.Key, Driver: req.Driver,
		Credential: req.Credential, Secret: req.Secret, Environment: req.Environment,
	}
	if err := h.service.Save(table); err != nil {
		return h.sendDataTableError(w, name, err)
	}
	return h.SendJSON(w, http.StatusOK, dtos.ToDataTableDTO(table))
}

// HandleDelete handles DELETE /v1/data-tables/{table}
// @Summary Delete a data table
// @Description The table can no longer be queried. It stays in the customer database with its rows.
// @Tags data-tables
// @Param table path string true "Data table name"
// @Success 204 "No Content"
// @Failure 404 {object} dtos.NotFoundError
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-tables/{table} [delete]
func (h *DataTableHandler) HandleDelete(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Info("received delete data table request from: %v remoteAddr: %s", from, r.RemoteAddr)

	name, err := h.GetPathParam(r, dataTablePathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataTablePathParam})
	}
	if err := h.service.Delete(name); err != nil {
		return h.sendDataTableError(w, name, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// sendDataTableError answers with the status that fits an error of the data table service. What a
// customer database says goes to the log only, since it can show names the caller should not see.
func (h *Handler) sendDataTableError(w http.ResponseWriter, name string, err error) error {
	switch {
	case errors.Is(err, services.ErrDataTableInvalid):
		return h.SendBadRequest(w, err, []string{"body"})
	case errors.Is(err, datamodel.ErrTableNotFound):
		return h.SendNotFound(w, fmt.Sprintf("data table %s not found", name), []string{dataTablePathParam})
	case errors.Is(err, sqlpkg.ErrBadQuery), errors.Is(err, sqlpkg.ErrTooManyItems):
		return h.sendQueryError(w, http.StatusUnprocessableEntity, InvalidQuery, err.Error())
	case errors.Is(err, services.ErrDataTableSetup):
		return h.sendQueryError(w, http.StatusConflict, DataTableSetup, err.Error())
	case errors.Is(err, services.ErrDataTableDatabase):
		h.Log().Error("query of data table %s failed: %s", name, err)
		return h.sendQueryError(w, http.StatusBadGateway, DatabaseError, "the database of this data table failed or took too long. The log of the server says why")
	}
	return h.SendInternalError(w, err)
}

func (h *Handler) sendQueryError(w http.ResponseWriter, status int, code, message string) error {
	return h.SendJSON(w, status, dtos.ErrorResponse{Message: message, Code: code, Fields: EmptyFields})
}
