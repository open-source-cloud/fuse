package tablegraph

import (
	"fmt"

	"github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// builder makes the types of one schema. GraphQL needs one name for each type in the whole schema.
type builder struct {
	types   names
	scalars map[string]*graphql.Scalar
	filters map[string]*graphql.InputObject
}

func newBuilder() *builder {
	b := &builder{types: names{}, scalars: map[string]*graphql.Scalar{}, filters: map[string]*graphql.InputObject{}}
	for _, taken := range []string{"Query", "String", "Int", "Float", "Boolean", "ID"} {
		b.types.take(taken)
	}
	for name, description := range map[string]string{
		"Long":     "A whole number of up to 64 bits. In variables, write one of more than 15 digits as text if your client rounds it.",
		"Decimal":  "An exact number, returned as text: \"12.50\".",
		"Date":     "A date: 2026-12-31.",
		"DateTime": "A date with a time, returned in UTC: 2026-12-31T10:00:00Z.",
		"UUID":     "A UUID.",
	} {
		b.types.take(name)
		b.scalars[name] = graphql.NewScalar(graphql.ScalarConfig{
			Name: name, Description: description,
			Serialize: func(v any) any { return v }, ParseValue: scalarValue, ParseLiteral: scalarLiteral,
		})
		b.types.take(name + "Filter")
	}
	for _, name := range []string{"String", "Float", "Boolean"} {
		b.types.take(name + "Filter")
	}
	return b
}

// scalarValue lets text and numbers in. The query then reads them as the type of the field, with an
// error that names it.
func scalarValue(v any) any {
	switch v.(type) {
	case string, int, int64, float64:
		return v
	}
	return nil
}

func scalarLiteral(v ast.Value) any {
	switch literal := v.(type) {
	case *ast.StringValue:
		return literal.Value
	case *ast.IntValue:
		return literal.Value
	case *ast.FloatValue:
		return literal.Value
	}
	return nil
}

func (b *builder) scalar(f *datamodel.Field) *graphql.Scalar {
	switch f.Type {
	case "integer":
		return b.scalars["Long"]
	case "number":
		return graphql.Float
	case "boolean":
		return graphql.Boolean
	}
	if _, _, ok := f.Decimal(); ok && f.Format == "" {
		return b.scalars["Decimal"]
	}
	switch f.Format {
	case "date":
		return b.scalars["Date"]
	case "date-time":
		return b.scalars["DateTime"]
	case "uuid":
		return b.scalars["UUID"]
	}
	return graphql.String
}

func (b *builder) output(s *shape, prefix string) graphql.Output {
	var t graphql.Output
	switch {
	case s.field != nil:
		t = b.scalar(s.field)
	case s.list != nil && plainItems(s.list):
		item := graphql.Output(b.scalar(&s.list.Fields[0]))
		if !s.list.Fields[0].Nullable {
			item = graphql.NewNonNull(item)
		}
		t = graphql.NewList(item)
	case s.list != nil:
		t = graphql.NewList(graphql.NewNonNull(b.object(s, prefix+capital(s.graph))))
	default:
		t = b.object(s, prefix+capital(s.graph))
	}
	if s.required() {
		return graphql.NewNonNull(t)
	}
	return t
}

func (b *builder) object(s *shape, name string) *graphql.Object {
	name = b.types.take(name)
	fields := graphql.Fields{}
	for _, c := range s.children {
		property, always := c.name, c.field == nil && c.list == nil && c.required()
		field := &graphql.Field{Type: b.output(c, name), Resolve: func(p graphql.ResolveParams) (any, error) {
			object, _ := p.Source.(map[string]any)
			if value := object[property]; value != nil || !always {
				return value, nil
			}
			// A row leaves out an object when all fields asked for are null.
			return map[string]any{}, nil
		}}
		if c.field != nil {
			field.Description = c.field.Description
		}
		fields[c.graph] = field
	}
	return graphql.NewObject(graphql.ObjectConfig{Name: name, Fields: fields})
}

// valueFilter is the type of the conditions on one value, shared by all fields of a kind.
func (b *builder) valueFilter(f *datamodel.Field) *graphql.InputObject {
	scalar := b.scalar(f)
	name := scalar.Name() + "Filter"
	if made, ok := b.filters[name]; ok {
		return made
	}
	fields := graphql.InputObjectConfigFieldMap{}
	add := func(t graphql.Input, operators ...string) {
		for _, operator := range operators {
			fields[operator] = &graphql.InputObjectFieldConfig{Type: t}
		}
	}
	add(scalar, "eq", "ne")
	add(graphql.Boolean, "isNull")
	if scalar != graphql.Boolean {
		add(graphql.NewList(graphql.NewNonNull(scalar)), "in", "notIn")
		add(scalar, "gt", "gte", "lt", "lte")
	}
	if scalar == graphql.String {
		add(scalar, "startsWith", "endsWith", "contains", "containsIgnoreCase")
	}
	b.filters[name] = graphql.NewInputObject(graphql.InputObjectConfig{Name: name, Fields: fields})
	return b.filters[name]
}

// where is the type of a filter on an object. All conditions of a filter must fit.
func (b *builder) where(s *shape, name string) *graphql.InputObject {
	name = b.types.take(name)
	fields := graphql.InputObjectConfigFieldMap{}
	for _, c := range s.children {
		if isGroup(c.name) || isGroup(c.graph) {
			continue
		}
		field := &graphql.InputObjectFieldConfig{}
		switch {
		case c.field != nil:
			field.Type = b.valueFilter(c.field)
		case c.list != nil:
			field.Type = b.some(c, name+capital(c.graph))
		default:
			field.Type = b.where(c, name+capital(c.graph))
		}
		fields[c.graph] = field
	}
	var t *graphql.InputObject
	t = graphql.NewInputObject(graphql.InputObjectConfig{Name: name, Fields: graphql.InputObjectConfigFieldMapThunk(func() graphql.InputObjectConfigFieldMap {
		fields[groupAnd] = &graphql.InputObjectFieldConfig{Type: graphql.NewList(graphql.NewNonNull(t)), Description: "All of these fit."}
		fields[groupOr] = &graphql.InputObjectFieldConfig{Type: graphql.NewList(graphql.NewNonNull(t)), Description: "At least one of these fits."}
		fields[groupNot] = &graphql.InputObjectFieldConfig{Type: t, Description: "This does not fit."}
		return fields
	})})
	return t
}

func (b *builder) some(list *shape, name string) *graphql.InputObject {
	var item graphql.Input
	if plainItems(list.list) {
		item = b.valueFilter(&list.list.Fields[0])
	} else {
		item = b.where(list, name+"Item")
	}
	return graphql.NewInputObject(graphql.InputObjectConfig{Name: b.types.take(name + "List"), Fields: graphql.InputObjectConfigFieldMap{
		"some": &graphql.InputObjectFieldConfig{Type: graphql.NewNonNull(item), Description: "At least one item fits."},
	}})
}

func (b *builder) sort(s *shape, prefix string) *graphql.InputObject {
	values, taken := graphql.EnumValueConfigMap{}, names{"true": {}, "false": {}, "null": {}}
	s.leaves("", func(name string, leaf *shape) {
		values[taken.take(name)] = &graphql.EnumValueConfig{Value: leaf.fullName()}
	})
	field := graphql.NewEnum(graphql.EnumConfig{Name: b.types.take(prefix + "Field"), Values: values})
	return graphql.NewInputObject(graphql.InputObjectConfig{Name: b.types.take(prefix + "Sort"), Fields: graphql.InputObjectConfigFieldMap{
		"field": &graphql.InputObjectFieldConfig{Type: graphql.NewNonNull(field)},
		"desc":  &graphql.InputObjectFieldConfig{Type: graphql.Boolean, Description: "From the last to the first."},
	}})
}

func describe(t Source) string {
	text := fmt.Sprintf("Rows of the data table %s.", t.Name)
	if t.Description != "" {
		text += " " + t.Description
	}
	return text
}
