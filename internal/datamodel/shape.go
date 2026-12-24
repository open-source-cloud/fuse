package datamodel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	typeObject  = "object"
	typeArray   = "array"
	typeString  = "string"
	typeInteger = "integer"
	typeNumber  = "number"
	typeBoolean = "boolean"
	typeNull    = "null"

	formatDate     = "date"
	formatDateTime = "date-time"

	// maxDepth stops data nested deeper than any real document.
	maxDepth = 100
	// maxExactFloat is 2^53: past it a float no longer holds every whole number.
	maxExactFloat = 1 << 53
	// maxShownText caps how much of a bad value an error shows.
	maxShownText = 60
)

var (
	// ErrConvert is wrapped when a value cannot be read as the type the model asks for.
	ErrConvert = errors.New("cannot read")
	errDepth   = fmt.Errorf("data is nested more than %d levels deep", maxDepth)
)

// Shape turns a flat row into the object the model describes and validates it. A name with dots,
// such as address.city, goes into nested objects, and each value is read as the type of its
// property: 1 as true, "10" as 10, JSON text as a list or object. Nothing is guessed: a value that
// does not fit is an error that names the field.
func (c *Compiled) Shape(row map[string]any) (map[string]any, error) {
	root := c.start()
	nested, err := c.nest(row, root)
	if err != nil {
		return nil, err
	}
	converted, err := c.convert(nested, root, "", 0)
	if err != nil {
		return nil, err
	}
	out, ok := converted.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: the data model %s does not describe an object", ErrConvert, c.Model.ID)
	}
	return out, c.Validate(out)
}

func (c *Compiled) start() place { return place{schema: c.root, document: refBase + c.Model.ID} }

// place is a schema, the address of the document it is in, which local references start from, and
// the JSON pointer to it in that document.
type place struct {
	schema   *jsonschema.Schema
	document string
	pointer  string
}

// inside returns the place of a schema that is part of p.
func (p place) inside(s *jsonschema.Schema, keys ...string) place {
	p.schema = s
	for _, key := range keys {
		p.pointer += "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
	}
	return p
}

// follow resolves $ref chains and the two ways to write "X or null". References written as anchors
// are not followed: their values are validated but not converted.
func (c *Compiled) follow(p place) place {
	for range maxDepth {
		next, ok := c.step(p)
		if !ok {
			return p
		}
		p = next
	}
	return p
}

// step follows one $ref, or the X of "X or null".
func (c *Compiled) step(p place) (place, bool) {
	if p.schema == nil {
		return p, false
	}
	if p.schema.Ref != "" {
		return c.reference(p)
	}
	options, keyword := p.schema.AnyOf, "anyOf"
	if len(options) == 0 {
		options, keyword = p.schema.OneOf, "oneOf"
	}
	i := onlyOption(p.schema, options)
	if i < 0 {
		return p, false
	}
	return p.inside(options[i], keyword, strconv.Itoa(i)), true
}

// onlyOption returns the index of the option of s that is not null in [X, {"type": "null"}], or -1.
func onlyOption(s *jsonschema.Schema, options []*jsonschema.Schema) int {
	found := -1
	if s.Type != "" || len(s.Types) > 0 || s.Properties != nil {
		return found
	}
	for i, option := range options {
		if option.Type == typeNull {
			continue
		}
		if found >= 0 {
			return -1
		}
		found = i
	}
	return found
}

func (c *Compiled) reference(p place) (place, bool) {
	base, err := url.Parse(p.document)
	if err != nil {
		return p, false
	}
	ref, err := url.Parse(p.schema.Ref)
	if err != nil {
		return p, false
	}
	target := base.ResolveReference(ref)
	fragment := target.Fragment
	target.Fragment = ""
	next := place{document: target.String()}
	document, ok := c.documents[next.document]
	if !ok {
		return p, false
	}
	next.schema = document
	switch parts := strings.Split(fragment, "/"); {
	case fragment == "":
		return next, true
	case len(parts) == 3 && parts[0] == "" && parts[1] == "$defs":
		next = next.inside(document.Defs[pointerName(parts[2])], parts[1], pointerName(parts[2]))
	case len(parts) == 3 && parts[0] == "" && parts[1] == "definitions":
		next = next.inside(document.Definitions[pointerName(parts[2])], parts[1], pointerName(parts[2]))
	default:
		return p, false
	}
	return next, next.schema != nil
}

func pointerName(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

// property returns the schema of a property. It also looks in allOf, which is how one model
// extends another.
func (c *Compiled) property(p place, name string) (place, bool) {
	return c.propertyAt(p, name, 0)
}

func (c *Compiled) propertyAt(p place, name string, depth int) (place, bool) {
	p = c.follow(p)
	if p.schema == nil || depth > maxDepth {
		return p, false
	}
	if s, ok := p.schema.Properties[name]; ok {
		return p.inside(s, "properties", name), true
	}
	for i, part := range p.schema.AllOf {
		if found, ok := c.propertyAt(p.inside(part, "allOf", strconv.Itoa(i)), name, depth+1); ok {
			return found, true
		}
	}
	return p, false
}

func (c *Compiled) requires(p place, name string) bool {
	return c.requiresAt(p, name, 0)
}

func (c *Compiled) requiresAt(p place, name string, depth int) bool {
	p = c.follow(p)
	if p.schema == nil || depth > maxDepth {
		return false
	}
	for _, required := range p.schema.Required {
		if required == name {
			return true
		}
	}
	for _, part := range p.schema.AllOf {
		if c.requiresAt(place{schema: part, document: p.document}, name, depth+1) {
			return true
		}
	}
	return false
}

// nest moves names with dots into objects. A property whose own name has the dot stays as it is.
func (c *Compiled) nest(row map[string]any, root place) (map[string]any, error) {
	out := make(map[string]any, len(row))
	made := map[string]struct{}{}
	for name, v := range row {
		if !strings.Contains(name, ".") {
			out[name] = v
		} else if _, declared := c.property(root, name); declared {
			out[name] = v
		}
	}
	for name, v := range row {
		if _, done := out[name]; done {
			continue
		}
		parts := strings.Split(name, ".")
		if len(parts) > maxDepth {
			return nil, errDepth
		}
		target, path := out, ""
		for _, part := range parts[:len(parts)-1] {
			path = join(path, part)
			next, exists := target[part]
			if !exists {
				next = map[string]any{}
				target[part] = next
				made[path] = struct{}{}
			}
			if _, ok := made[path]; !ok {
				return nil, fmt.Errorf("%q and %q cannot both be fields of one row", path, name)
			}
			target = next.(map[string]any)
		}
		last := parts[len(parts)-1]
		if _, exists := target[last]; exists {
			return nil, fmt.Errorf("%q cannot be both a value and an object", name)
		}
		target[last] = v
	}
	if len(made) > 0 {
		c.dropEmpty(out, root, "", made)
	}
	return out, nil
}

// dropEmpty turns an object that nest made only of nulls into null, or leaves it out when the model
// does not require it. That is what a LEFT JOIN without a match looks like.
func (c *Compiled) dropEmpty(object map[string]any, at place, path string, made map[string]struct{}) {
	for name, v := range object {
		full := join(path, name)
		if _, ok := made[full]; !ok {
			continue
		}
		child := v.(map[string]any)
		property, declared := c.property(at, name)
		c.dropEmpty(child, property, full, made)
		if !allNull(child) || !declared {
			continue
		}
		switch {
		case c.nullable(property):
			object[name] = nil
		case !c.requires(at, name):
			delete(object, name)
		}
	}
}

func allNull(object map[string]any) bool {
	for _, v := range object {
		if v != nil {
			return false
		}
	}
	return true
}

func (c *Compiled) nullable(p place) bool {
	for range maxDepth {
		if p.schema == nil {
			return false
		}
		if p.schema.Ref != "" {
			next, ok := c.reference(p)
			if !ok {
				return false
			}
			p = next
			continue
		}
		for _, option := range append(append([]*jsonschema.Schema{p.schema}, p.schema.AnyOf...), p.schema.OneOf...) {
			if hasType(option, typeNull) || option.Type == "" && len(option.Types) == 0 && slices.Contains(option.Enum, nil) {
				return true
			}
		}
		return false
	}
	return false
}

func hasType(s *jsonschema.Schema, name string) bool {
	if s.Type == name {
		return true
	}
	for _, t := range s.Types {
		if t == name {
			return true
		}
	}
	return false
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// convert reads v as the type its schema asks for. Data the schema says nothing about stays as it is.
func (c *Compiled) convert(v any, at place, path string, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errDepth
	}
	nullable := c.nullable(at)
	at = c.follow(at)
	if v == nil || at.schema == nil {
		return v, nil
	}
	v, err := c.convertType(v, at.schema, nullable)
	if err != nil {
		if path == "" {
			return nil, err
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for name, item := range t {
			property, declared := c.property(at, name)
			if !declared {
				out[name] = item
				continue
			}
			if out[name], err = c.convert(item, property, join(path, name), depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	case []any:
		if at.schema.Items == nil {
			return t, nil
		}
		out := make([]any, len(t))
		for i, item := range t {
			items := place{schema: at.schema.Items, document: at.document}
			if out[i], err = c.convert(item, items, join(path, strconv.Itoa(i)), depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}

func (c *Compiled) convertType(v any, s *jsonschema.Schema, nullable bool) (any, error) {
	types := s.Types
	if s.Type != "" {
		types = []string{s.Type}
	}
	wanted := make([]string, 0, len(types))
	for _, t := range types {
		if t != typeNull {
			wanted = append(wanted, t)
		}
	}
	if len(wanted) == 0 {
		return v, nil
	}
	for _, t := range wanted {
		if isType(v, t) {
			if t == typeString {
				return readTime(v, s.Format)
			}
			return v, nil
		}
	}
	// Files have no null, so empty text stands for it where text is not wanted.
	if text, ok := v.(string); ok && nullable && strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var first error
	for _, t := range wanted {
		converted, err := readAs(v, t)
		if err == nil {
			return converted, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

func isType(v any, t string) bool {
	switch t {
	case typeObject:
		_, ok := v.(map[string]any)
		return ok
	case typeArray:
		_, ok := v.([]any)
		return ok
	case typeString:
		_, ok := v.(string)
		return ok
	case typeBoolean:
		_, ok := v.(bool)
		return ok
	case typeInteger:
		_, ok := wholeNumber(v)
		return ok
	case typeNumber:
		_, isFloat := float(v)
		_, isWhole := wholeNumber(v)
		return isFloat || isWhole
	}
	return false
}

func readAs(v any, t string) (any, error) {
	text, isText := v.(string)
	switch t {
	case typeInteger:
		if isText {
			if i, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
				return i, nil
			}
		}
	case typeNumber:
		if isText {
			f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
			if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, nil
			}
		}
	case typeBoolean:
		if b, ok := readBool(v); ok {
			return b, nil
		}
	case typeString:
		if i, ok := wholeNumber(v); ok {
			return i, nil
		}
		if f, ok := float(v); ok {
			return strconv.FormatFloat(f, 'f', -1, 64), nil
		}
	case typeArray, typeObject:
		if isText {
			if parsed, err := parseJSON(text); err == nil && isType(parsed, t) {
				return parsed, nil
			}
		}
	}
	return nil, unreadable(v, t)
}

// readBool accepts what databases without a boolean type use. "\x00" and "\x01" are MySQL BIT(1).
func readBool(v any) (value, ok bool) {
	text, isText := v.(string)
	if i, whole := wholeNumber(v); whole {
		text, isText = i, true
	}
	if !isText {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "1", "true", "t", "\x01":
		return true, true
	case "0", "false", "f", "\x00":
		return false, true
	}
	return false, false
}

// wholeNumber returns a whole number as text, whatever Go type holds it.
func wholeNumber(v any) (string, bool) {
	if f, ok := float(v); ok {
		if f != math.Trunc(f) || math.Abs(f) > maxExactFloat {
			return "", false
		}
		return strconv.FormatInt(int64(f), 10), true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), true
	}
	return "", false
}

func float(v any) (float64, bool) {
	switch f := v.(type) {
	case float64:
		return f, true
	case float32:
		return float64(f), true
	}
	return 0, false
}

func parseJSON(text string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("more than one JSON value")
	}
	return PlainNumbers(v), nil
}

// PlainNumbers turns json.Number into int64 or float64. Whole numbers stay exact, which they
// would not when decoded to float64.
func PlainNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		f, _ := t.Float64()
		return f
	case []any:
		for i := range t {
			t[i] = PlainNumbers(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = PlainNumbers(t[k])
		}
	}
	return v
}

// timeLayouts are how databases and drivers write a date with a time. One without a zone is UTC.
var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", time.DateOnly}

func readTime(v any, format string) (any, error) {
	if format != formatDate && format != formatDateTime {
		return v, nil
	}
	for _, layout := range timeLayouts {
		t, err := time.Parse(layout, strings.TrimSpace(v.(string)))
		if err != nil {
			continue
		}
		if format == formatDateTime {
			return t.Format(time.RFC3339Nano), nil
		}
		// A date column comes as midnight. A time of day would be lost, so it is an error.
		if t.Hour()+t.Minute()+t.Second()+t.Nanosecond() == 0 {
			return t.Format(time.DateOnly), nil
		}
	}
	return nil, unreadable(v, format)
}

func unreadable(v any, as string) error {
	shown := []rune(fmt.Sprint(v))
	if len(shown) > maxShownText {
		shown = append(shown[:maxShownText], []rune("...")...)
	}
	return fmt.Errorf("%w %q as %s", ErrConvert, string(shown), as)
}
