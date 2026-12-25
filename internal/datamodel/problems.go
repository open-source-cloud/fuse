package datamodel

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// maxProblems is how many problems one check reports.
const maxProblems = 50

// partAddress is the base of the small schemas that check one part of a document. No model can have
// this name.
const partAddress = refBase + "_part"

// Problem is one thing wrong with checked data.
type Problem struct {
	// Field is where it is, such as items.0.sku. It is empty for the data as a whole.
	Field   string `json:"field" example:"items.0.quantity"`
	Message string `json:"message" example:"must be an integer, got the text \"10\""`
}

func (p Problem) String() string {
	if p.Field == "" {
		return p.Message
	}
	return p.Field + ": " + p.Message
}

// Problems is everything found wrong with checked data. It is never empty when used as an error.
type Problems []Problem

func (p Problems) Error() string {
	texts := make([]string, len(p))
	for i, problem := range p {
		texts[i] = problem.String()
	}
	return strings.Join(texts, "; ")
}

// Check validates plain JSON data and says everything that is wrong with it, not only the first
// thing. It returns nil for good data. The validator decides what is good: this only finds out where
// the trouble is, by asking it again about each part.
func (c *Compiled) Check(v any) Problems {
	if c.resolved.Validate(v) == nil {
		return nil
	}
	r := &report{model: c, parts: map[string]*jsonschema.Resolved{}}
	r.check(v, c.start(), "", 0)
	return r.found
}

type report struct {
	model *Compiled
	parts map[string]*jsonschema.Resolved
	found Problems
}

func (r *report) full() bool { return len(r.found) >= maxProblems }

func (r *report) add(field, message string) {
	if !r.full() {
		r.found = append(r.found, Problem{Field: field, Message: message})
	}
}

func (r *report) check(v any, at place, path string, depth int) {
	if r.full() {
		return
	}
	err := r.validate(v, at)
	if err == nil {
		return
	}
	before, target := len(r.found), r.model.follow(at)
	if depth < maxDepth && target.schema != nil {
		switch t := v.(type) {
		case map[string]any:
			r.object(t, at, path, depth)
		case []any:
			r.items(t, target, path, depth)
		}
	}
	// Nothing inside is wrong on its own, so the problem is this value.
	if len(r.found) == before {
		r.add(path, explain(v, target.schema, err))
	}
}

func (r *report) object(object map[string]any, at place, path string, depth int) {
	for _, name := range r.model.required(at, 0) {
		if _, ok := object[name]; !ok {
			r.add(join(path, name), "is required")
		}
	}
	closed := r.model.closed(at)
	for _, name := range slices.Sorted(maps.Keys(object)) {
		property, declared := r.model.property(at, name)
		switch {
		case declared:
			r.check(object[name], property, join(path, name), depth+1)
		case closed && !r.model.optional(at, name, 0):
			r.add(join(path, name), "is not a known field")
		}
	}
}

func (r *report) items(list []any, at place, path string, depth int) {
	for i, item := range list {
		schema := at.schema.Items
		keys := []string{"items"}
		switch {
		case i < len(at.schema.PrefixItems):
			schema, keys = at.schema.PrefixItems[i], []string{"prefixItems", strconv.Itoa(i)}
		case i < len(at.schema.ItemsArray):
			schema, keys = at.schema.ItemsArray[i], []string{"items", strconv.Itoa(i)}
		}
		if schema != nil {
			r.check(item, at.inside(schema, keys...), join(path, strconv.Itoa(i)), depth+1)
		}
	}
}

// validate asks the validator about one part of the data and the part of the schema it belongs to.
func (r *report) validate(v any, at place) error {
	address := at.document + "#" + at.pointer
	part, known := r.parts[address]
	if !known {
		var err error
		part, err = r.model.resolve(&jsonschema.Schema{
			Schema: r.model.root.Schema,
			Ref:    at.document + "#" + escapeFragment(at.pointer),
		}, partAddress)
		if err != nil {
			return err
		}
		r.parts[address] = part
	}
	return part.Validate(v)
}

// escapeFragment writes a JSON pointer as the fragment of an address.
func escapeFragment(pointer string) string {
	return strings.NewReplacer("%", "%25", "#", "%23", " ", "%20").Replace(pointer)
}

// required returns the names the schemas at p ask for, those of allOf included.
func (c *Compiled) required(p place, depth int) []string {
	p = c.follow(p)
	if p.schema == nil || depth > maxDepth {
		return nil
	}
	names := slices.Clone(p.schema.Required)
	for i, part := range p.schema.AllOf {
		for _, name := range c.required(p.inside(part, "allOf", strconv.Itoa(i)), depth+1) {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// closed reports whether p, or a schema it stands for, refuses properties it does not list.
func (c *Compiled) closed(p place) bool {
	for range maxDepth {
		if p.schema == nil {
			return false
		}
		if refusesAll(p.schema.AdditionalProperties) || refusesAll(p.schema.UnevaluatedProperties) {
			return true
		}
		next, ok := c.step(p)
		if !ok {
			return false
		}
		p = next
	}
	return false
}

// refusesAll recognizes false, which the library reads as {"not": {}}.
func refusesAll(s *jsonschema.Schema) bool {
	return s != nil && s.Not != nil && reflect.ValueOf(*s.Not).IsZero()
}

// optional reports whether a property may be allowed by something that depends on the data: a
// pattern, or one of several shapes.
func (c *Compiled) optional(p place, name string, depth int) bool {
	p = c.follow(p)
	if p.schema == nil || depth > maxDepth {
		return false
	}
	s := p.schema
	if len(s.PatternProperties) > 0 || len(s.DependentSchemas) > 0 {
		return true
	}
	for _, part := range slices.Concat(s.AnyOf, s.OneOf, s.AllOf, []*jsonschema.Schema{s.Then, s.Else}) {
		at := place{schema: part, document: p.document}
		if _, declared := c.property(at, name); declared || c.optional(at, name, depth+1) {
			return true
		}
	}
	return false
}

// typeNames are how messages call the types.
var typeNames = map[string]string{
	typeObject: "an object", typeArray: "a list", typeString: "text", typeInteger: "an integer",
	typeNumber: "a number", typeBoolean: "true or false", typeNull: "null",
}

func explain(v any, s *jsonschema.Schema, err error) string {
	if s != nil {
		if wanted := wantedTypes(s); len(wanted) > 0 && !slices.ContainsFunc(wanted, func(t string) bool { return isType(v, t) || (v == nil && t == typeNull) }) {
			names := make([]string, len(wanted))
			for i, t := range wanted {
				names[i] = typeNames[t]
			}
			return "must be " + strings.Join(names, " or ") + ", got " + describe(v)
		}
		if len(s.Enum) > 0 && !slices.ContainsFunc(s.Enum, func(option any) bool { return reflect.DeepEqual(option, v) }) {
			return "must be one of " + shorten(listed(s.Enum)) + ", got " + describe(v)
		}
		if len(s.AnyOf)+len(s.OneOf) > 0 {
			return "does not match any of the shapes the schema allows, or matches more than one"
		}
		if limit := overLimit(v, s); limit != "" {
			return limit
		}
	}
	return plainError(err)
}

// overLimit names the simple limit a value breaks.
func overLimit(v any, s *jsonschema.Schema) string {
	number, isNumber := float(v)
	text, isText := v.(string)
	length := len([]rune(text))
	list, isList := v.([]any)
	switch {
	case isNumber && s.Minimum != nil && number < *s.Minimum:
		return "must be at least " + strconv.FormatFloat(*s.Minimum, 'f', -1, 64)
	case isNumber && s.Maximum != nil && number > *s.Maximum:
		return "must be at most " + strconv.FormatFloat(*s.Maximum, 'f', -1, 64)
	case isText && s.MinLength != nil && length < *s.MinLength:
		return fmt.Sprintf("must have at least %d characters", *s.MinLength)
	case isText && s.MaxLength != nil && length > *s.MaxLength:
		return fmt.Sprintf("must have at most %d characters", *s.MaxLength)
	case isList && s.MinItems != nil && len(list) < *s.MinItems:
		return fmt.Sprintf("must have at least %d items", *s.MinItems)
	case isList && s.MaxItems != nil && len(list) > *s.MaxItems:
		return fmt.Sprintf("must have at most %d items", *s.MaxItems)
	}
	return ""
}

func wantedTypes(s *jsonschema.Schema) []string {
	if s.Type != "" {
		return []string{s.Type}
	}
	return s.Types
}

func listed(options []any) string {
	texts := make([]string, len(options))
	for i, option := range options {
		raw, _ := json.Marshal(option)
		texts[i] = string(raw)
	}
	return strings.Join(texts, ", ")
}

func describe(v any) string {
	switch t := v.(type) {
	case nil:
		return typeNull
	case string:
		return "the text " + strconv.Quote(cut(t))
	case bool:
		return strconv.FormatBool(t)
	case map[string]any:
		return typeNames[typeObject]
	case []any:
		return typeNames[typeArray]
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("a %T", v)
	}
	return "the number " + cut(string(raw))
}

func cut(text string) string {
	runes := []rune(text)
	if len(runes) <= maxShownText {
		return text
	}
	return string(runes[:maxShownText]) + "..."
}

// plainError drops the validator's own path, which names schemas instead of fields.
func plainError(err error) string {
	for strings.HasPrefix(err.Error(), "validating ") {
		inner := errors.Unwrap(err)
		if inner == nil {
			break
		}
		err = inner
	}
	return cutMessage(err.Error())
}

func cutMessage(text string) string {
	const most = 300
	if runes := []rune(text); len(runes) > most {
		return string(runes[:most]) + "..."
	}
	return text
}

// IsObject reports whether the model describes an object.
func (c *Compiled) IsObject() bool {
	return c.isObject(c.start(), 0)
}

func (c *Compiled) isObject(p place, depth int) bool {
	p = c.follow(p)
	if p.schema == nil || depth > maxDepth {
		return false
	}
	if p.schema.Type == typeObject || p.schema.Properties != nil {
		return true
	}
	for i, part := range p.schema.AllOf {
		if c.isObject(p.inside(part, "allOf", strconv.Itoa(i)), depth+1) {
			return true
		}
	}
	options, keyword := p.schema.OneOf, "oneOf"
	if len(options) == 0 {
		options, keyword = p.schema.AnyOf, "anyOf"
	}
	for i, option := range options {
		if !c.isObject(p.inside(option, keyword, strconv.Itoa(i)), depth+1) {
			return false
		}
	}
	return len(options) > 0
}

// FromText reads values that are always text on the wire, such as the parameters of an address, as
// the types their properties ask for: 10 as an integer, true as a boolean, a repeated name as a list.
// Text that does not fit its type stays text, for Check to refuse with the rest.
func (c *Compiled) FromText(values map[string][]string) map[string]any {
	out := make(map[string]any, len(values))
	for name, texts := range values {
		property, declared := c.property(c.start(), name)
		if declared {
			property = c.follow(property)
		}
		if declared && property.schema != nil && slices.Contains(wantedTypes(property.schema), typeArray) {
			item := place{}
			if property.schema.Items != nil {
				item = c.follow(property.inside(property.schema.Items, "items"))
			}
			out[name] = textList(texts, item.schema)
			continue
		}
		if len(texts) != 1 {
			out[name] = textList(texts, nil)
			continue
		}
		out[name] = readText(texts[0], property.schema)
	}
	return out
}

func textList(texts []string, s *jsonschema.Schema) []any {
	list := make([]any, len(texts))
	for i, text := range texts {
		list[i] = readText(text, s)
	}
	return list
}

func readText(text string, s *jsonschema.Schema) any {
	if s == nil {
		return text
	}
	wanted := wantedTypes(s)
	switch {
	case slices.Contains(wanted, typeString):
		return text
	case slices.Contains(wanted, typeInteger), slices.Contains(wanted, typeNumber):
		var number *float64
		if err := json.Unmarshal([]byte(text), &number); err == nil && number != nil {
			return *number
		}
	case slices.Contains(wanted, typeBoolean):
		var truth *bool
		if err := json.Unmarshal([]byte(text), &truth); err == nil && truth != nil {
			return *truth
		}
	}
	return text
}

// Plain returns a value as JSON data has it: maps, lists, text, numbers and booleans.
func Plain(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var plain any
	err = json.Unmarshal(raw, &plain)
	return plain, err
}
