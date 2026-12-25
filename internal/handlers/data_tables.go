package handlers

import (
	"net/http"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	// DataTablesHandlerName is the name of the data table list handler
	DataTablesHandlerName = "data_tables_handler"
	// DataTablesHandlerPoolName is the name of the data table list handler pool
	DataTablesHandlerPoolName = "data_tables_handler_pool"
)

type (
	// DataTablesHandlerFactory is the factory for the data table list handler
	DataTablesHandlerFactory HandlerFactory[*DataTablesHandler]

	// DataTablesHandler is the data table list handler
	DataTablesHandler struct {
		Handler
		service services.DataTableService
	}
)

// NewDataTablesHandler creates a new data table list handler factory
func NewDataTablesHandler(service services.DataTableService) *DataTablesHandlerFactory {
	return &DataTablesHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &DataTablesHandler{service: service}
		},
	}
}

// HandleGet handles GET /v1/data-tables
// @Summary List data tables
// @Description Lists the tables that may be queried
// @Tags data-tables
// @Produce json
// @Success 200 {object} dtos.DataTableListResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/data-tables [get]
func (h *DataTablesHandler) HandleGet(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received list data tables request from: %v remoteAddr: %s", from, r.RemoteAddr)

	tables, err := h.service.List()
	if err != nil {
		return h.SendInternalError(w, err)
	}
	items := make([]dtos.DataTableDTO, len(tables))
	for i, t := range tables {
		items[i] = dtos.ToDataTableDTO(t)
	}
	return h.SendJSON(w, http.StatusOK, dtos.DataTableListResponse{Items: items})
}
