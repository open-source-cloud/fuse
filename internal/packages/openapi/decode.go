package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// decodeDocument parses a JSON or YAML document into maps, slices and scalars. Decoding a YAML
// mapping straight into Go values checks duplicate keys in quadratic time (a 40,000-key mapping
// takes seconds), so JSON goes through encoding/json and YAML is parsed into nodes, which is
// linear, and converted here.
func decodeDocument(raw []byte) (any, error) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err == nil && !dec.More() {
			return jsonNumbers(v), nil
		}
	}
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	c := &nodeConverter{seen: make(map[*yaml.Node]any)}
	return c.value(&root)
}

// jsonNumbers turns json.Number into int or float64, the types YAML decoding gives.
func jsonNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = jsonNumbers(item)
		}
	case []any:
		for i, item := range val {
			val[i] = jsonNumbers(item)
		}
	case json.Number:
		if i, err := strconv.Atoi(val.String()); err == nil {
			return i
		}
		f, _ := val.Float64()
		return f
	}
	return v
}

// maxMergedKeys bounds the keys copied by YAML merge keys, which can multiply like aliases.
const maxMergedKeys = 1_000_000

// nodeConverter converts YAML nodes. An anchored node is converted once and shared by its
// aliases, so an alias bomb stays a small graph instead of being expanded.
type nodeConverter struct {
	seen   map[*yaml.Node]any
	merged int
}

func (c *nodeConverter) value(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return c.value(n.Content[0])
	case yaml.AliasNode:
		return c.value(n.Alias)
	}
	if v, ok := c.seen[n]; ok {
		return v, nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		return c.mapping(n)
	case yaml.SequenceNode:
		c.remember(n, nil)
		list := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			v, err := c.value(item)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		c.remember(n, list)
		return list, nil
	case yaml.ScalarNode:
		if n.ShortTag() == "!!str" {
			return n.Value, nil
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	return nil, fmt.Errorf("unsupported YAML node kind %d", n.Kind)
}

// remember records an anchored node's value; nil marks one being converted, so an alias to an
// ancestor reads as null instead of recursing forever.
func (c *nodeConverter) remember(n *yaml.Node, v any) {
	if n.Anchor != "" {
		c.seen[n] = v
	}
}

// mapping converts a mapping, applying YAML merge keys (<<) without overriding explicit keys.
func (c *nodeConverter) mapping(n *yaml.Node) (map[string]any, error) {
	c.remember(n, nil)
	out := make(map[string]any, len(n.Content)/2)
	var merges []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, val := n.Content[i], n.Content[i+1]
		if key.Kind == yaml.ScalarNode && key.ShortTag() == "!!merge" {
			merges = append(merges, val)
			continue
		}
		v, err := c.value(val)
		if err != nil {
			return nil, err
		}
		out[key.Value] = v
	}
	for _, merge := range merges {
		sources := []*yaml.Node{merge}
		if merge.Kind == yaml.SequenceNode {
			sources = merge.Content
		}
		for _, src := range sources {
			v, err := c.value(src)
			if err != nil {
				return nil, err
			}
			if c.merged += len(asMap(v)); c.merged > maxMergedKeys {
				return nil, fmt.Errorf("more than %d keys copied by YAML merge keys (<<)", maxMergedKeys)
			}
			for k, item := range asMap(v) {
				if _, explicit := out[k]; !explicit {
					out[k] = item
				}
			}
		}
	}
	c.remember(n, out)
	return out, nil
}
