package datamodel

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
)

const draft2020 = "https://json-schema.org/draft/2020-12/schema"

// CompileStrict is Compile for data that comes from outside: an object that lists its properties
// refuses any other one, at every level. An object that lists none stays open, and so does one that
// says so itself with additionalProperties or unevaluatedProperties.
func (r *Registry) CompileStrict(model *Model) (*Compiled, error) {
	c, err := r.Compile(model)
	if err != nil {
		return nil, err
	}
	// What to close is decided first, on the schemas as written, and then all of it is changed.
	var open []*jsonschema.Schema
	for address, document := range c.documents {
		if err := readAsDraft2020(document); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalidSchema, address, err)
		}
		root := place{schema: document, document: address}
		if document == c.root && c.listsProperties(root, 0) {
			open = append(open, document)
		}
		open = c.openObjects(root, open)
	}
	for _, s := range open {
		// This is how the library writes false.
		s.UnevaluatedProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}
	}
	if c.resolved, err = c.resolve(c.root, refBase+model.ID); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSchema, err)
	}
	return c, nil
}

// errDraft7 is returned for the few keywords that only draft 7 has.
var errDraft7 = errors.New(`lists in "items", "additionalItems" and "dependencies" are not supported in strict mode, use the 2020-12 keywords`)

// readAsDraft2020 makes a draft 7 document count as 2020-12, because draft 7 ignores what stands
// beside a $ref, which is where an object is closed. The two only differ in a few keywords.
func readAsDraft2020(document *jsonschema.Schema) error {
	if document.Schema == "" || document.Schema == draft2020 {
		return nil
	}
	var usesOld func(p place) bool
	usesOld = func(p place) bool {
		s := p.schema
		if s.ItemsArray != nil || s.AdditionalItems != nil || s.DependencySchemas != nil || s.DependencyStrings != nil {
			return true
		}
		values, parts := children(p)
		return slices.ContainsFunc(slices.Concat(values, parts), usesOld)
	}
	if usesOld(place{schema: document}) {
		return errDraft7
	}
	document.Schema = draft2020
	return nil
}

// openObjects adds to found the schemas under p that describe a whole value and list its properties.
// The parts of an allOf, anyOf or oneOf and the targets of a $ref describe a value together with
// others, so they are not closed on their own.
func (c *Compiled) openObjects(p place, found []*jsonschema.Schema) []*jsonschema.Schema {
	values, parts := children(p)
	for _, child := range values {
		if c.listsProperties(child, 0) {
			found = append(found, child.schema)
		}
		found = c.openObjects(child, found)
	}
	for _, child := range parts {
		found = c.openObjects(child, found)
	}
	return found
}

// children returns the schemas directly under p: those of a property or an item, and those that
// describe the same value as p or are only there to be referred to. Conditions (not, if, contains)
// are left out, because closing one would change what it means.
func children(p place) (values, parts []place) {
	s := p.schema
	for name, child := range s.Properties {
		values = append(values, p.inside(child, "properties", name))
	}
	for pattern, child := range s.PatternProperties {
		values = append(values, p.inside(child, "patternProperties", pattern))
	}
	for i, child := range s.PrefixItems {
		values = append(values, p.inside(child, "prefixItems", strconv.Itoa(i)))
	}
	if s.Items != nil {
		values = append(values, p.inside(s.Items, "items"))
	}
	if s.AdditionalProperties != nil {
		values = append(values, p.inside(s.AdditionalProperties, "additionalProperties"))
	}
	for name, child := range s.Defs {
		parts = append(parts, p.inside(child, "$defs", name))
	}
	for name, child := range s.Definitions {
		parts = append(parts, p.inside(child, "definitions", name))
	}
	for keyword, group := range map[string][]*jsonschema.Schema{"allOf": s.AllOf, "anyOf": s.AnyOf, "oneOf": s.OneOf} {
		for i, child := range group {
			parts = append(parts, p.inside(child, keyword, strconv.Itoa(i)))
		}
	}
	for keyword, child := range map[string]*jsonschema.Schema{"then": s.Then, "else": s.Else} {
		if child != nil {
			parts = append(parts, p.inside(child, keyword))
		}
	}
	return values, parts
}

// listsProperties reports whether the value p describes has listed properties and nothing that says
// how to treat the others.
func (c *Compiled) listsProperties(p place, depth int) bool {
	s := p.schema
	if s == nil || depth > maxDepth || s.AdditionalProperties != nil || s.UnevaluatedProperties != nil {
		return false
	}
	if len(s.Properties) > 0 {
		return true
	}
	if s.Ref != "" {
		if target, ok := c.reference(p); ok && c.listsProperties(target, depth+1) {
			return true
		}
	}
	for keyword, group := range map[string][]*jsonschema.Schema{"allOf": s.AllOf, "anyOf": s.AnyOf, "oneOf": s.OneOf} {
		for i, part := range group {
			if c.listsProperties(p.inside(part, keyword, strconv.Itoa(i)), depth+1) {
				return true
			}
		}
	}
	return false
}

// resolve prepares a schema whose references are all in documents that were loaded before.
func (c *Compiled) resolve(s *jsonschema.Schema, base string) (*jsonschema.Resolved, error) {
	return s.Resolve(&jsonschema.ResolveOptions{
		BaseURI: base,
		Loader: func(uri *url.URL) (*jsonschema.Schema, error) {
			if document, ok := c.documents[uri.String()]; ok {
				return document, nil
			}
			return nil, fmt.Errorf("unknown document %s", uri)
		},
	})
}
