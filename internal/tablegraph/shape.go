// Package tablegraph describes data tables as a read-only GraphQL schema, made while the server runs
// since tables and data models change without a deploy (ADR-0088). It turns the arguments and fields
// of a GraphQL query into the filters and fields of a data table query.
package tablegraph

import (
	"strings"
	"unicode"

	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// shape is a value of a data model with the name it has in GraphQL. A value with neither field nor
// list is an object.
type shape struct {
	// name is the property in the data model.
	name string
	// path leads to it from the start of the row, or of the item it is in.
	path []string
	// graph is the name in GraphQL.
	graph    string
	field    *datamodel.Field
	list     *datamodel.List
	children []*shape
	names    names
}

// names gives each thing in one place its own name.
type names map[string]struct{}

func (n names) take(name string) string {
	for _, taken := n[name]; taken; _, taken = n[name] {
		name += "_"
	}
	n[name] = struct{}{}
	return name
}

// graphName makes a GraphQL name: letters without accents, digits and _, not starting with a digit
// or with the __ that GraphQL keeps for itself.
func graphName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == '_' || r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	for strings.HasPrefix(out, "__") {
		out = out[1:]
	}
	if out == "" || out[0] >= '0' && out[0] <= '9' {
		out = "_" + out
	}
	return out
}

// camelName joins the parts of tariff-codes as tariffCodes.
func camelName(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '.' })
	for i, part := range parts {
		if i > 0 {
			parts[i] = capital(part)
		}
	}
	return graphName(strings.Join(parts, ""))
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func shapeOf(t *datamodel.Table) *shape {
	root := &shape{names: names{}}
	for i := range t.Fields {
		root.add(t.Fields[i].Path).field = &t.Fields[i]
	}
	for i := range t.Lists {
		list := root.add(t.Lists[i].Path)
		list.list = &t.Lists[i]
		if plainItems(&t.Lists[i]) {
			continue
		}
		for n := range t.Lists[i].Fields {
			list.add(t.Lists[i].Fields[n].Path).field = &t.Lists[i].Fields[n]
		}
	}
	return root
}

// plainItems reports whether the items of a list are values and not objects.
func plainItems(l *datamodel.List) bool {
	return len(l.Fields) == 1 && len(l.Fields[0].Path) == 0
}

func (s *shape) add(path []string) *shape {
	at := s
	for i, name := range path {
		next := at.child(name)
		if next == nil {
			next = &shape{name: name, path: path[:i+1], graph: at.names.take(graphName(name)), names: names{}}
			at.children = append(at.children, next)
		}
		at = next
	}
	return at
}

func (s *shape) child(name string) *shape {
	for _, c := range s.children {
		if c.name == name {
			return c
		}
	}
	return nil
}

func (s *shape) byGraphName(name string) *shape {
	for _, c := range s.children {
		if c.graph == name {
			return c
		}
	}
	return nil
}

func (s *shape) fullName() string {
	return strings.Join(s.path, ".")
}

// required reports whether a row always has the value: an object is there when one of its values is.
func (s *shape) required() bool {
	switch {
	case s.list != nil:
		return true
	case s.field != nil:
		return !s.field.Nullable
	}
	for _, c := range s.children {
		if c.list == nil && c.required() {
			return true
		}
	}
	return false
}

// leaves calls visit for each plain value outside of lists, which is what rows can be sorted by.
func (s *shape) leaves(prefix string, visit func(name string, leaf *shape)) {
	for _, c := range s.children {
		switch {
		case c.list != nil:
		case c.field != nil:
			visit(prefix+c.graph, c)
		default:
			c.leaves(prefix+c.graph+"_", visit)
		}
	}
}

// isGroup reports whether a filter reads the name as a group of conditions. A field with that name
// cannot be filtered.
func isGroup(name string) bool {
	return name == groupAnd || name == groupOr || name == groupNot
}

const (
	groupAnd = "and"
	groupOr  = "or"
	groupNot = "not"
)

// filter turns the where argument into the filter of a data table query, with the names of the model.
func (s *shape) filter(where map[string]any) map[string]any {
	out := make(map[string]any, len(where))
	for name, value := range where {
		switch name {
		case groupAnd, groupOr:
			items, _ := value.([]any)
			list := make([]any, len(items))
			for i, item := range items {
				inner, _ := item.(map[string]any)
				list[i] = s.filter(inner)
			}
			out[name] = list
			continue
		case groupNot:
			inner, _ := value.(map[string]any)
			out[name] = s.filter(inner)
			continue
		}
		child := s.byGraphName(name)
		inner, isObject := value.(map[string]any)
		if child == nil || !isObject {
			continue
		}
		switch {
		case child.list != nil && !plainItems(child.list):
			// The empty filter stands for any item.
			some, _ := inner["some"].(map[string]any)
			out[child.name] = map[string]any{"some": child.filter(some)}
		case child.list != nil, child.field != nil:
			out[child.name] = inner
		default:
			out[child.name] = child.filter(inner)
		}
	}
	return out
}
