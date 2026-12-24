package tablegraph

import (
	"context"
	"errors"
	"fmt"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/gqlerrors"
	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"
	"github.com/graphql-go/graphql/language/source"
)

const (
	// maxQueryBytes caps the text of a query. Values belong in variables, which have their own limit.
	maxQueryBytes = 20_000
	// maxNesting stops a query before the parser, which calls itself for each level.
	maxNesting = 50
	// maxSelections caps the fields of a query with its fragments put in place.
	maxSelections = 2000
	// maxTableQueries is how many tables, or pages of one, a query may read.
	maxTableQueries = 10
	// maxIntrospectionLists is how often a query may go from types to their fields and back. Tools
	// that read the schema need one.
	maxIntrospectionLists = 2
)

// Request is a GraphQL request.
type Request struct {
	Query         string
	OperationName string
	Variables     map[string]any
}

// Do answers a request. valid is false when the request was refused before any table was read.
func (s *Schema) Do(ctx context.Context, r Request) (result *graphql.Result, valid bool) {
	document, err := parse(r)
	if err != nil {
		return &graphql.Result{Errors: gqlerrors.FormatErrors(err)}, false
	}
	if checked := graphql.ValidateDocument(&s.schema, document, nil); !checked.IsValid {
		return &graphql.Result{Errors: checked.Errors}, false
	}
	return graphql.Execute(graphql.ExecuteParams{
		Schema: s.schema, AST: document, OperationName: r.OperationName, Args: r.Variables, Context: ctx,
	}), true
}

func parse(r Request) (*ast.Document, error) {
	if len(r.Query) > maxQueryBytes {
		return nil, fmt.Errorf("the query has more than %d bytes: give long lists as variables", maxQueryBytes)
	}
	depth := 0
	for _, c := range []byte(r.Query) {
		switch c {
		case '{', '[', '(':
			if depth++; depth > maxNesting {
				return nil, fmt.Errorf("the query is nested more than %d levels deep", maxNesting)
			}
		case '}', ']', ')':
			depth--
		}
	}
	document, err := parser.Parse(parser.ParseParams{Source: source.NewSource(&source.Source{Body: []byte(r.Query), Name: "GraphQL request"})})
	if err != nil {
		return nil, err
	}
	return document, checkDocument(document, r.Variables)
}

// checker limits what a query costs, and refuses nulls that the library would leave out of a filter
// without a word.
type checker struct {
	fragments  map[string]*ast.FragmentDefinition
	open       map[string]bool
	variables  map[string]any
	selections int
}

func checkDocument(document *ast.Document, variables map[string]any) error {
	c := &checker{fragments: map[string]*ast.FragmentDefinition{}, open: map[string]bool{}, variables: variables}
	for name, value := range variables {
		if value != nil && hasNull(value) {
			return fmt.Errorf("the variable %s has a null inside, which is not read as a filter: leave the field out, or use isNull", name)
		}
	}
	var operations []*ast.OperationDefinition
	for _, definition := range document.Definitions {
		switch d := definition.(type) {
		case *ast.FragmentDefinition:
			c.fragments[d.Name.Value] = d
		case *ast.OperationDefinition:
			operations = append(operations, d)
		}
	}
	// A fragment that contains itself crashes the validation of the library, also when no operation
	// uses it.
	for name, fragment := range c.fragments {
		c.open[name] = true
		if err := c.walk(fragment.SelectionSet, 0, nil); err != nil {
			return err
		}
		c.open[name] = false
	}
	for _, operation := range operations {
		if operation.Operation != ast.OperationTypeQuery {
			return fmt.Errorf("only queries are supported, not a %s", operation.Operation)
		}
		tables := 0
		if err := c.walk(operation.SelectionSet, 0, func(f *ast.Field) {
			if f.Name.Value != "__schema" && f.Name.Value != "__type" && f.Name.Value != "__typename" {
				tables++
			}
		}); err != nil {
			return err
		}
		if tables > maxTableQueries {
			return fmt.Errorf("the query reads more than %d tables", maxTableQueries)
		}
	}
	return nil
}

func hasNull(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case []any:
		for _, item := range v {
			if hasNull(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if hasNull(item) {
				return true
			}
		}
	}
	return false
}

var errTooLarge = fmt.Errorf("the query has more than %d fields", maxSelections)

// walk visits every field with fragments put in place. top is called for the fields of the first
// level only.
func (c *checker) walk(set *ast.SelectionSet, lists int, top func(*ast.Field)) error {
	if set == nil {
		return nil
	}
	for _, item := range set.Selections {
		if c.selections++; c.selections > maxSelections {
			return errTooLarge
		}
		var err error
		switch item := item.(type) {
		case *ast.Field:
			if top != nil {
				top(item)
			}
			err = c.field(item, lists)
		case *ast.InlineFragment:
			err = c.walk(item.SelectionSet, lists, top)
		case *ast.FragmentSpread:
			name := item.Name.Value
			fragment := c.fragments[name]
			if fragment == nil {
				// Validation says that it is missing.
				continue
			}
			if c.open[name] {
				return fmt.Errorf("the fragment %s contains itself", name)
			}
			c.open[name] = true
			err = c.walk(fragment.SelectionSet, lists, top)
			c.open[name] = false
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) field(f *ast.Field, lists int) error {
	switch f.Name.Value {
	case "fields", "inputFields", "interfaces", "possibleTypes":
		// A field of a table may have such a name too, and is only one level deep.
		if lists++; lists > maxIntrospectionLists {
			return errors.New("the query asks for the fields of types inside the fields of types too many times")
		}
	}
	for _, argument := range f.Arguments {
		if err := c.noNull(argument.Value, false); err != nil {
			return err
		}
	}
	return c.walk(f.SelectionSet, lists, nil)
}

func (c *checker) noNull(v ast.Value, inside bool) error {
	switch v := v.(type) {
	case *ast.Variable:
		if value, given := c.variables[v.Name.Value]; inside && given && value == nil {
			return fmt.Errorf("the variable %s is null inside a filter: leave it out, or use isNull", v.Name.Value)
		}
	case *ast.ListValue:
		for _, item := range v.Values {
			if err := c.noNull(item, true); err != nil {
				return err
			}
		}
	case *ast.ObjectValue:
		for _, field := range v.Fields {
			if err := c.noNull(field.Value, true); err != nil {
				return err
			}
		}
	}
	return nil
}
