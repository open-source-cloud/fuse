package datamodel

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
)

// maxTableDepth is how many objects may be inside each other in a table. It also ends a model that
// refers to itself.
const maxTableDepth = 10

// ErrNoTable is wrapped when a model cannot be kept in tables.
var ErrNoTable = errors.New("this data model cannot be a table")

// Field is a value of a model that fits one column.
type Field struct {
	// Path leads to the value: address, city. It is empty for the values of a list of plain values.
	Path []string
	// Type is string, integer, number or boolean.
	Type   string
	Format string
	// Pattern is set for text.
	Pattern string
	// MaxLength is 0 when the model does not limit the text.
	MaxLength int
	// Nullable is true when the value may be null or missing, alone or with the object it is in.
	Nullable bool
	// AcceptsNull is true when the value itself may be null, not only missing.
	AcceptsNull bool
	// Description is what the model says about the value.
	Description string
}

// Name is the field as a person writes it: address.city.
func (f Field) Name() string {
	return strings.Join(f.Path, ".")
}

// List is a list of a model, which needs a table of its own.
type List struct {
	Path []string
	// Fields are those of each item. A list of plain values has one, without a path.
	Fields []Field
}

// Name is the list as a person writes it.
func (l List) Name() string {
	return strings.Join(l.Path, ".")
}

// Table is a model seen as rows: its plain values, with those of nested objects, and its lists.
type Table struct {
	Fields []Field
	Lists  []List
}

// Table returns the columns and child tables that hold the objects of the model. Each value needs
// one known type, and a list cannot be inside another list.
func (c *Compiled) Table() (*Table, error) {
	t := &Table{}
	if err := c.collect(t, place{schema: c.root, document: refBase + c.Model.ID}, nil, false, 0); err != nil {
		return nil, err
	}
	if len(t.Fields) == 0 {
		return nil, fmt.Errorf("%w: %s has no fields", ErrNoTable, c.Model.ID)
	}
	return t, nil
}

func (c *Compiled) collect(t *Table, at place, path []string, optional bool, depth int) error {
	if depth > maxTableDepth {
		return fmt.Errorf("%w: %s is nested more than %d levels deep", ErrNoTable, strings.Join(path, "."), maxTableDepth)
	}
	for _, name := range c.propertyNames(at, 0) {
		property, _ := c.property(at, name)
		field := append(slices.Clone(path), name)
		nullable := optional || !c.requires(at, name)
		if err := c.collectValue(t, property, field, nullable, depth); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiled) collectValue(t *Table, property place, path []string, nullable bool, depth int) error {
	value := c.follow(property)
	typ, err := onlyType(value.schema)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNoTable, strings.Join(path, "."), err)
	}
	switch typ {
	case typeObject:
		if len(c.propertyNames(value, 0)) == 0 {
			return fmt.Errorf("%w: %s is an object without properties", ErrNoTable, strings.Join(path, "."))
		}
		return c.collect(t, value, path, nullable || c.nullable(property), depth+1)
	case typeArray:
		return c.collectList(t, value, path, depth)
	}
	t.Fields = append(t.Fields, newField(value.schema, typ, path, nullable, c.nullable(property)))
	return nil
}

func (c *Compiled) collectList(t *Table, list place, path []string, depth int) error {
	name := strings.Join(path, ".")
	if list.schema.Items == nil {
		return fmt.Errorf("%w: %s does not say what its items are", ErrNoTable, name)
	}
	items := place{schema: list.schema.Items, document: list.document}
	nullable := c.nullable(items)
	item := c.follow(items)
	typ, err := onlyType(item.schema)
	if err != nil {
		return fmt.Errorf("%w: items of %s: %w", ErrNoTable, name, err)
	}
	inner := &Table{}
	switch typ {
	case typeArray:
		return fmt.Errorf("%w: %s is a list of lists", ErrNoTable, name)
	case typeObject:
		if nullable {
			return fmt.Errorf("%w: %s is a list of objects that may be null", ErrNoTable, name)
		}
		if err := c.collect(inner, item, nil, false, depth+1); err != nil {
			return fmt.Errorf("items of %s: %w", name, err)
		}
		if len(inner.Lists) > 0 {
			return fmt.Errorf("%w: %s has the list %s inside it", ErrNoTable, name, inner.Lists[0].Name())
		}
		if len(inner.Fields) == 0 {
			return fmt.Errorf("%w: the items of %s have no properties", ErrNoTable, name)
		}
	default:
		inner.Fields = []Field{newField(item.schema, typ, nil, false, nullable)}
	}
	t.Lists = append(t.Lists, List{Path: path, Fields: inner.Fields})
	return nil
}

// propertyNames lists the properties of an object in the order of the document, first those it takes
// from other schemas with allOf.
func (c *Compiled) propertyNames(p place, depth int) []string {
	p = c.follow(p)
	if p.schema == nil || depth > maxTableDepth {
		return nil
	}
	var names []string
	add := func(more []string) {
		for _, name := range more {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	for _, part := range p.schema.AllOf {
		add(c.propertyNames(place{schema: part, document: p.document}, depth+1))
	}
	add(p.schema.PropertyOrder)
	return names
}

func onlyType(s *jsonschema.Schema) (string, error) {
	if s == nil {
		return "", errors.New("it has no type")
	}
	types := s.Types
	if s.Type != "" {
		types = []string{s.Type}
	}
	var found []string
	for _, t := range types {
		if t != typeNull {
			found = append(found, t)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return "", fmt.Errorf("it has more than one type: %s", strings.Join(found, ", "))
	case len(s.Properties) > 0 || len(s.AllOf) > 0:
		return typeObject, nil
	case len(s.Enum) > 0 && allText(s.Enum):
		return typeString, nil
	}
	return "", errors.New("it has no type")
}

func allText(values []any) bool {
	for _, v := range values {
		if _, ok := v.(string); !ok && v != nil {
			return false
		}
	}
	return true
}

func newField(s *jsonschema.Schema, typ string, path []string, missing, null bool) Field {
	f := Field{Path: path, Type: typ, Nullable: missing || null, AcceptsNull: null, Description: s.Description}
	if typ != typeString {
		return f
	}
	f.Format, f.Pattern = s.Format, s.Pattern
	if s.MaxLength != nil {
		f.MaxLength = *s.MaxLength
	}
	if len(s.Enum) > 0 && allText(s.Enum) {
		f.MaxLength = 1
		for _, v := range s.Enum {
			text, _ := v.(string)
			f.MaxLength = max(f.MaxLength, utf8.RuneCountInString(text))
		}
	}
	return f
}

// Split takes an object of the model apart: the values of Fields and, for each of Lists, the values
// of its items. A field that has no column is an error, since it would be lost.
func (t *Table) Split(object map[string]any) (values []any, lists [][][]any, err error) {
	known := newBranch()
	for _, f := range t.Fields {
		known.add(f.Path)
	}
	for _, l := range t.Lists {
		known.add(l.Path)
	}
	if err := known.check(object, ""); err != nil {
		return nil, nil, err
	}
	values = pick(object, t.Fields)
	lists = make([][][]any, len(t.Lists))
	for i, l := range t.Lists {
		items, _ := at(object, l.Path).([]any)
		if lists[i], err = splitItems(l, items); err != nil {
			return nil, nil, err
		}
	}
	return values, lists, nil
}

func splitItems(l List, items []any) ([][]any, error) {
	known := newBranch()
	for _, f := range l.Fields {
		known.add(f.Path)
	}
	out := make([][]any, len(items))
	for i, item := range items {
		if len(l.Fields) == 1 && len(l.Fields[0].Path) == 0 {
			out[i] = []any{item}
			continue
		}
		object, _ := item.(map[string]any)
		if err := known.check(object, l.Name()+"."+strconv.Itoa(i)); err != nil {
			return nil, err
		}
		out[i] = pick(object, l.Fields)
	}
	return out, nil
}

func pick(object map[string]any, fields []Field) []any {
	values := make([]any, len(fields))
	for i, f := range fields {
		values[i] = at(object, f.Path)
	}
	return values
}

func at(object map[string]any, path []string) any {
	var v any = object
	for _, name := range path {
		inner, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = inner[name]
	}
	return v
}

// branch holds the names an object may have. One without children is a value.
type branch struct {
	children map[string]*branch
}

func newBranch() *branch {
	return &branch{children: map[string]*branch{}}
}

func (b *branch) add(path []string) {
	for _, name := range path {
		next, ok := b.children[name]
		if !ok {
			next = newBranch()
			b.children[name] = next
		}
		b = next
	}
}

func (b *branch) check(object map[string]any, path string) error {
	for name, v := range object {
		child, ok := b.children[name]
		if !ok {
			return fmt.Errorf("%s is not in the data model, so it has no column", join(path, name))
		}
		inner, isObject := v.(map[string]any)
		if !isObject || len(child.children) == 0 {
			continue
		}
		if err := child.check(inner, join(path, name)); err != nil {
			return err
		}
	}
	return nil
}

var decimalSizes = regexp.MustCompile(`^\^-\?\[0-9\]\{1,([0-9]{1,3})\}(?:\(\\\.\[0-9\]\{1,([0-9]{1,3})\}\)\?)?\$$`)

// AnyDecimal is the pattern of an exact number written as text, of any size.
const AnyDecimal = `^-?[0-9]+(\.[0-9]+)?$`

// DecimalPattern is the pattern of an exact number with up to the given digits before and after the
// point.
func DecimalPattern(whole, decimals int) string {
	pattern := `^-?[0-9]{1,` + strconv.Itoa(max(whole, 1)) + `}`
	if decimals > 0 {
		pattern += `(\.[0-9]{1,` + strconv.Itoa(decimals) + `})?`
	}
	return pattern + `$`
}

// Decimal reads the size of an exact number from the pattern of a text field. Both sizes are 0 when
// the pattern allows any.
func (f Field) Decimal() (whole, decimals int, ok bool) {
	if f.Type != typeString {
		return 0, 0, false
	}
	if f.Pattern == AnyDecimal {
		return 0, 0, true
	}
	found := decimalSizes.FindStringSubmatch(f.Pattern)
	if found == nil {
		return 0, 0, false
	}
	whole, _ = strconv.Atoi(found[1])
	decimals, _ = strconv.Atoi(found[2])
	return whole, decimals, whole > 0
}
