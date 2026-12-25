package handlers

import (
	"context"
	"io"
	"net/http"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataTableQueryHandlerName is the name of the data table query handler
	DataTableQueryHandlerName = "data_table_query_handler"
	// DataTableQueryHandlerPoolName is the name of the data table query handler pool
	DataTableQueryHandlerPoolName = "data_table_query_handler_pool"
)

type (
	// DataTableQueryHandlerFactory is the factory for the data table query handler
	DataTableQueryHandlerFactory HandlerFactory[*DataTableQueryHandler]

	// DataTableQueryHandler is the data table query handler
	DataTableQueryHandler struct {
		Handler
		service services.DataTableService
	}
)

// NewDataTableQueryHandler creates a new data table query handler factory
func NewDataTableQueryHandler(service services.DataTableService) *DataTableQueryHandlerFactory {
	return &DataTableQueryHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataTableQueryHandler{service: service}
		},
	}
}

// dataTableQueryTimeout is how long the customer database has to answer.
const dataTableQueryTimeout = 30 * time.Second

// HandlePost handles POST and QUERY /v1/data-tables/{table}/query
// @Summary Query a data table
// @Description Returns the rows that fit a filter, page by page. The same call works with the HTTP QUERY method (RFC 10008), which tells clients that it only reads and can be repeated.
// @Tags data-tables
// @Accept json
// @Produce json
// @Param table path string true "Data table name"
// @Param request body dtos.DataTableQueryRequest true "Filter, fields, sort and page"
// @Success 200 {object} dtos.DataTableQueryResponse
// @Failure 400 {object} dtos.BadRequestError
// @Failure 404 {object} dtos.NotFoundError
// @Failure 409 {object} dtos.ErrorResponse
// @Failure 422 {object} dtos.ErrorResponse
// @Failure 502 {object} dtos.ErrorResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-tables/{table}/query [post]
func (h *DataTableQueryHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received query data table request from: %v remoteAddr: %s", from, r.RemoteAddr)

	name, err := h.GetPathParam(r, dataTablePathParam)
	if err != nil {
		return h.SendBadRequest(w, err, []string{dataTablePathParam})
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDataTableBytes))
	if err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	query, err := sqlpkg.ParseFindQuery(body)
	if err != nil {
		return h.SendBadRequest(w, err, []string{"body"})
	}
	ctx, cancel := context.WithTimeout(r.Context(), dataTableQueryTimeout)
	defer cancel()
	page, err := h.service.Query(ctx, name, query)
	if err != nil {
		return h.sendDataTableError(w, name, err)
	}
	w.Header().Set("Cache-Control", "no-store")
	return h.SendJSON(w, http.StatusOK, dtos.DataTableQueryResponse{Rows: page.Rows, NextCursor: page.NextCursor, Total: page.Total})
}
