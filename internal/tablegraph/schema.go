package tablegraph

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	sqlpkg "github.com/open-source-cloud/fuse/internal/packages/functions/sql"
)

// ErrNoTables is returned when there is nothing to query.
var ErrNoTables = errors.New("no data table can be queried yet")

type (
	// Source is a data table and what its rows hold.
	Source struct {
		Name        string
		Description string
		Table       *datamodel.Table
	}

	// Find reads one page of a data table.
	Find func(ctx context.Context, table string, q sqlpkg.FindQuery) (*sqlpkg.Page, error)

	// Schema answers GraphQL queries over a set of data tables.
	Schema struct {
		schema graphql.Schema
	}
)

// New makes a schema with one field for each table: tariff-codes is tariffCodes.
func New(tables []Source, find Find) (*Schema, error) {
	if len(tables) == 0 {
		return nil, ErrNoTables
	}
	tables = append([]Source{}, tables...)
	sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	b, queries, fields := newBuilder(), names{}, graphql.Fields{}
	for _, t := range tables {
		name := queries.take(camelName(t.Name))
		fields[name] = b.query(t, capital(name), find)
	}
	schema, err := graphql.NewSchema(graphql.SchemaConfig{Query: graphql.NewObject(graphql.ObjectConfig{Name: "Query", Fields: fields})})
	if err != nil {
		return nil, fmt.Errorf("make the GraphQL schema: %w", err)
	}
	return &Schema{schema: schema}, nil
}

const (
	fieldRows  = "rows"
	fieldTotal = "total"
)

func (b *builder) query(t Source, name string, find Find) *graphql.Field {
	row := shapeOf(t.Table)
	page := graphql.NewObject(graphql.ObjectConfig{Name: b.types.take(name + "Page"), Fields: graphql.Fields{
		fieldRows: &graphql.Field{
			Type: graphql.NewNonNull(graphql.NewList(graphql.NewNonNull(b.object(row, name)))),
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return p.Source.(*sqlpkg.Page).Rows, nil
			},
		},
		"nextCursor": &graphql.Field{
			Type: graphql.String, Description: "Give it as cursor to read the next page. Null on the last one.",
			Resolve: func(p graphql.ResolveParams) (any, error) {
				if next := p.Source.(*sqlpkg.Page).NextCursor; next != "" {
					return next, nil
				}
				return nil, nil
			},
		},
		fieldTotal: &graphql.Field{
			Type: graphql.NewNonNull(b.scalars["Long"]), Description: "All rows that fit. Counting takes longer on a large table.",
			Resolve: func(p graphql.ResolveParams) (any, error) {
				return *p.Source.(*sqlpkg.Page).Total, nil
			},
		},
	}})
	return &graphql.Field{
		Type: graphql.NewNonNull(page), Description: describe(t),
		Args: graphql.FieldConfigArgument{
			"where":  {Type: b.where(row, name+"Where"), Description: "Every row when it is missing."},
			"sort":   {Type: graphql.NewList(graphql.NewNonNull(b.sort(row, name))), Description: "The key comes last by itself."},
			"limit":  {Type: graphql.Int, Description: "Rows of a page: 100, up to 1000."},
			"cursor": {Type: graphql.String, Description: "nextCursor of the page before."},
		},
		Resolve: func(p graphql.ResolveParams) (any, error) {
			page, err := find(p.Context, t.Name, row.findQuery(p))
			if err != nil {
				return nil, err
			}
			return page, nil
		},
	}
}

func (s *shape) findQuery(p graphql.ResolveParams) sqlpkg.FindQuery {
	var q sqlpkg.FindQuery
	if where, ok := p.Args["where"].(map[string]any); ok {
		q.Where = s.filter(where)
	}
	list, _ := p.Args["sort"].([]any)
	for _, item := range list {
		given, _ := item.(map[string]any)
		field, _ := given["field"].(string)
		desc, _ := given["desc"].(bool)
		q.Sort = append(q.Sort, sqlpkg.SortField{Field: field, Desc: desc})
	}
	if limit, given := p.Args["limit"].(int); given {
		if q.Limit = limit; limit == 0 {
			// In a query 0 stands for the default.
			q.Limit = -1
		}
	}
	q.Cursor, _ = p.Args["cursor"].(string)

	asked := &selection{fragments: p.Info.Fragments, names: map[string]struct{}{}}
	for _, field := range p.Info.FieldASTs {
		asked.page(field.SelectionSet, s, &q)
	}
	if len(q.Select) == 0 {
		// Only the total or the cursor was asked for, and an empty list stands for every field.
		s.leaves("", func(_ string, leaf *shape) {
			if len(q.Select) == 0 {
				q.Select = []string{leaf.fullName()}
			}
		})
	}
	return q
}

// selection finds which fields of the rows a query asks for, so that no others are read. It does not
// look at @skip and @include, which may only make it read a field too many.
type selection struct {
	fragments map[string]ast.Definition
	names     map[string]struct{}
}

func (s *selection) each(set *ast.SelectionSet, visit func(*ast.Field)) {
	if set == nil {
		return
	}
	for _, item := range set.Selections {
		switch item := item.(type) {
		case *ast.Field:
			visit(item)
		case *ast.InlineFragment:
			s.each(item.SelectionSet, visit)
		case *ast.FragmentSpread:
			if fragment, ok := s.fragments[item.Name.Value].(*ast.FragmentDefinition); ok {
				s.each(fragment.SelectionSet, visit)
			}
		}
	}
}

func (s *selection) page(set *ast.SelectionSet, row *shape, q *sqlpkg.FindQuery) {
	s.each(set, func(field *ast.Field) {
		switch field.Name.Value {
		case fieldRows:
			s.object(field.SelectionSet, row, q)
		case fieldTotal:
			q.Total = true
		}
	})
}

func (s *selection) object(set *ast.SelectionSet, at *shape, q *sqlpkg.FindQuery) {
	s.each(set, func(field *ast.Field) {
		child := at.byGraphName(field.Name.Value)
		if child == nil {
			return
		}
		if child.field == nil && child.list == nil {
			s.object(field.SelectionSet, child, q)
			return
		}
		name := child.fullName()
		if _, twice := s.names[name]; !twice {
			s.names[name] = struct{}{}
			q.Select = append(q.Select, name)
		}
	})
}
