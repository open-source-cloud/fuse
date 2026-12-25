package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"ergo.services/ergo/gen"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/tablegraph"
)

const (
	// GraphQLHandlerName is the name of the GraphQL handler
	GraphQLHandlerName = "graphql_handler"
	// GraphQLHandlerPoolName is the name of the GraphQL handler pool
	GraphQLHandlerPoolName = "graphql_handler_pool"

	graphQLPath = "/v1/graphql"
)

type (
	// GraphQLHandlerFactory is the factory for the GraphQL handler
	GraphQLHandlerFactory HandlerFactory[*GraphQLHandler]

	// GraphQLHandler answers GraphQL queries over the data tables
	GraphQLHandler struct {
		Handler
		service services.GraphQLService
	}
)

// NewGraphQLHandler creates a new GraphQL handler factory
func NewGraphQLHandler(service services.GraphQLService) *GraphQLHandlerFactory {
	return &GraphQLHandlerFactory{
		Factory: func() gen.ProcessBehavior {
			return &GraphQLHandler{service: service}
		},
	}
}

// HandlePost handles POST and QUERY /v1/graphql
// @Summary Query the data tables with GraphQL
// @Description Each data table is a field of the query, with the filters, sort and pages of the REST query. It only reads. The same call works with the HTTP QUERY method (RFC 10008). An error of one table comes in errors, with status 200.
// @Tags data-tables
// @Accept json
// @Produce json
// @Param request body dtos.GraphQLRequest true "GraphQL request"
// @Success 200 {object} dtos.GraphQLResponse
// @Failure 400 {object} dtos.GraphQLResponse
// @Failure 500 {object} dtos.InternalServerErrorResponse
// @Security BearerAuth
// @Router /v1/graphql [post]
func (h *GraphQLHandler) HandlePost(from gen.PID, w http.ResponseWriter, r *http.Request) error {
	h.Log().Debug("received GraphQL request from: %v remoteAddr: %s", from, r.RemoteAddr)

	var req dtos.GraphQLRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDataTableBytes))
	decoder.UseNumber()
	if err := decoder.Decode(&req); err != nil {
		return h.sendGraphQLError(w, "the body must be a JSON object with query: "+err.Error())
	}
	ctx, cancel := context.WithTimeout(r.Context(), dataTableQueryTimeout)
	defer cancel()
	variables, _ := datamodel.PlainNumbers(req.Variables).(map[string]any)
	result, valid, err := h.service.Query(ctx, tablegraph.Request{Query: req.Query, OperationName: req.OperationName, Variables: variables})
	if errors.Is(err, tablegraph.ErrNoTables) {
		return h.sendGraphQLError(w, err.Error())
	}
	if err != nil {
		return h.SendInternalError(w, err)
	}
	w.Header().Set("Cache-Control", "no-store")
	if !valid {
		return h.SendJSON(w, http.StatusBadRequest, result)
	}
	return h.SendJSON(w, http.StatusOK, result)
}

func (h *GraphQLHandler) sendGraphQLError(w http.ResponseWriter, message string) error {
	return h.SendJSON(w, http.StatusBadRequest, dtos.GraphQLResponse{Errors: []dtos.GraphQLError{{Message: message}}})
}
