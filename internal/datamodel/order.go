package datamodel

import (
	"bytes"
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
)

// keepOrder records the order in which the document lists its properties, which decoding into maps
// loses. Tables made from a model list their columns in that order.
func keepOrder(s *jsonschema.Schema, doc json.RawMessage) {
	if s == nil {
		return
	}
	names, parts := members(doc)
	if names == nil {
		return
	}
	properties, bodies := members(parts["properties"])
	s.PropertyOrder = properties
	for name, body := range bodies {
		keepOrder(s.Properties[name], body)
	}
	for key, defs := range map[string]map[string]*jsonschema.Schema{"$defs": s.Defs, "definitions": s.Definitions} {
		_, bodies := members(parts[key])
		for name, body := range bodies {
			keepOrder(defs[name], body)
		}
	}
	keepOrder(s.Items, parts["items"])
	for key, options := range map[string][]*jsonschema.Schema{"allOf": s.AllOf, "anyOf": s.AnyOf, "oneOf": s.OneOf} {
		var bodies []json.RawMessage
		if json.Unmarshal(parts[key], &bodies) != nil || len(bodies) != len(options) {
			continue
		}
		for i, option := range options {
			keepOrder(option, bodies[i])
		}
	}
}

// members returns the keys of a JSON object in order and its values, or nil for anything else.
func members(doc json.RawMessage) ([]string, map[string]json.RawMessage) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, nil
	}
	names, values := []string{}, map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, nil
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, nil
		}
		name, _ := key.(string)
		if _, twice := values[name]; !twice {
			names = append(names, name)
		}
		values[name] = value
	}
	return names, values
}
