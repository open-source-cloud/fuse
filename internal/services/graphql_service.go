package services

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/graphql-go/graphql"
	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/tablegraph"
)

type (
	// GraphQLService answers GraphQL queries over the data tables (ADR-0088).
	GraphQLService interface {
		// Query answers a request. valid is false when it was refused before any table was read.
		Query(ctx context.Context, r tablegraph.Request) (result *graphql.Result, valid bool, err error)
	}

	// DefaultGraphQLService is the default GraphQLService implementation. It keeps the schema until a
	// data table or a data model changes.
	DefaultGraphQLService struct {
		tables   DataTableService
		models   repositories.DataModelRepository
		registry *datamodel.Registry

		mu     sync.Mutex
		made   string
		schema *tablegraph.Schema
	}
)

// NewGraphQLService returns a new GraphQLService.
func NewGraphQLService(tables DataTableService, models repositories.DataModelRepository, registry *datamodel.Registry) GraphQLService {
	return &DefaultGraphQLService{tables: tables, models: models, registry: registry}
}

// Query answers a GraphQL request.
func (s *DefaultGraphQLService) Query(ctx context.Context, r tablegraph.Request) (*graphql.Result, bool, error) {
	schema, err := s.current()
	if err != nil {
		return nil, false, err
	}
	result, valid := schema.Do(ctx, r)
	return result, valid, nil
}

func (s *DefaultGraphQLService) current() (*tablegraph.Schema, error) {
	tables, err := s.tables.List()
	if err != nil {
		return nil, err
	}
	models, err := s.models.List()
	if err != nil {
		return nil, err
	}
	// A model may refer to others, so a change in any of them makes the schema again.
	var state strings.Builder
	for _, t := range tables {
		fmt.Fprintf(&state, "%s %d\n", t.Name, t.UpdatedAt.UnixNano())
	}
	for _, m := range models {
		fmt.Fprintf(&state, "%s@%d %d\n", m.ID, m.Version, m.CreatedAt.UnixNano())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.schema != nil && s.made == state.String() {
		return s.schema, nil
	}
	sources := make([]tablegraph.Source, 0, len(tables))
	for _, t := range tables {
		source, err := s.source(t)
		if err != nil {
			// One table that cannot be used does not take the others away.
			log.Warn().Err(err).Str("dataTable", t.Name).Msg("data table left out of the GraphQL schema")
			continue
		}
		sources = append(sources, source)
	}
	schema, err := tablegraph.New(sources, s.find)
	if err != nil {
		return nil, err
	}
	s.schema, s.made = schema, state.String()
	return schema, nil
}

func (s *DefaultGraphQLService) source(t *datamodel.DataTable) (tablegraph.Source, error) {
	model, err := s.registry.Load(t.DataModel)
	if err != nil {
		return tablegraph.Source{}, err
	}
	table, err := model.Table()
	return tablegraph.Source{Name: t.Name, Description: model.Model.Description, Table: table}, err
}

func (s *DefaultGraphQLService) find(ctx context.Context, table string, q sqlpkg.FindQuery) (*sqlpkg.Page, error) {
	page, err := s.tables.Query(ctx, table, q)
	if err == nil {
		return page, nil
	}
	code, message, hidden := DataTableQueryError(err)
	if hidden {
		log.Error().Err(err).Str("dataTable", table).Msg("GraphQL query failed")
	}
	if code == "" {
		code, message = "INTERNAL_SERVER_ERROR", "Internal server error"
	}
	return nil, &tablegraph.Error{Code: code, Message: message}
}
