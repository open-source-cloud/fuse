package workflow

import (
	"errors"
	"fmt"
	"maps"
)

// checkUndo reports the undo of a node that CheckUndo refuses, or whose function does not exist.
func (c *schemaChecker) checkUndo() {
	for i, node := range c.schema.Nodes {
		if node == nil || node.Undo == nil {
			continue
		}
		path := fmt.Sprintf("nodes[%d].undo", i)
		if field, err := node.checkUndo(); err != nil {
			code := ProblemInputNotAllowed
			if errors.Is(err, ErrInvalidUndo) {
				code = ProblemInvalidUndo
			}
			c.fail(code, path+field, "%s", err)
		}
		c.addUndoNode(node, path)
	}
}

// addUndoNode makes the function that undoes a node look like a node after it, so that the checks of
// an edge fit its input too.
func (c *schemaChecker) addUndoNode(node *NodeSchema, path string) {
	if node.ID == "" || node.Undo.Function == "" || c.nodes[node.ID] != node {
		return
	}
	id := "undo of " + node.ID
	c.nodes[id] = &NodeSchema{ID: id, Function: node.Undo.Function}
	before := maps.Clone(c.mayRunBefore(node.ID))
	before[node.ID] = true
	c.before[id] = before
	c.undos = append(c.undos, checkedEdge{
		EdgeSchema: &EdgeSchema{ID: id, From: node.ID, To: id, Input: node.Undo.Input}, path: path,
	})
	if c.lookups.Function == nil {
		return
	}
	metadata, err := c.lookups.Function(node.Undo.Function)
	if err != nil {
		c.fail(ProblemUnknownFunction, path+".function", "function %q: %s", node.Undo.Function, err)
		return
	}
	c.functions[id] = metadata
}

// checkUndoInputs checks the inputs of the functions that undo a step.
func (c *schemaChecker) checkUndoInputs() {
	for _, edge := range c.undos {
		given := map[string]bool{}
		for i, mapping := range edge.Input {
			c.checkMapping(edge, mapping, fmt.Sprintf("%s.input[%d]", edge.path, i))
			given[mapping.MapTo] = true
		}
		if c.functions[edge.To] == nil {
			continue
		}
		for _, name := range missingInputs(c.functions[edge.To], given) {
			c.warn(ProblemMissingInput, edge.path, "function %q requires the input %q, and the undo does not map it", c.nodes[edge.To].Function, name)
		}
	}
}
