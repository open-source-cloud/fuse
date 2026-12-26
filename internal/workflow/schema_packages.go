package workflow

import (
	"slices"
	"strings"
)

// UsesPackage reports whether a step of the schema, the undo of one, or a tool an agent is given, is a
// function of the package. A tool that is only known when the step runs is not seen.
func (f *GraphSchema) UsesPackage(packageID string) bool {
	uses := func(function string) bool {
		slash := strings.LastIndex(function, "/")
		return slash > 0 && function[:slash] == packageID
	}
	functions := make(map[string]string, len(f.Nodes))
	for _, node := range f.Nodes {
		functions[node.ID] = node.Function
		if uses(node.Function) || node.Undo != nil && uses(node.Undo.Function) {
			return true
		}
	}
	return slices.ContainsFunc(f.Edges, func(edge *EdgeSchema) bool {
		return functions[edge.To] == agentFunctionID && slices.ContainsFunc(edge.Input, func(mapping InputMapping) bool {
			return slices.ContainsFunc(agentToolFunctions(mapping), uses)
		})
	})
}

// agentToolFunctions returns the functions that an input of an agent, written in the schema, names as
// tools.
func agentToolFunctions(mapping InputMapping) []string {
	if mapping.Source != SourceSchema {
		return nil
	}
	list, _ := mapping.Value.([]any)
	var functions []string
	for _, item := range list {
		switch mapping.MapTo {
		case "allowedTools":
			if function, ok := item.(string); ok {
				functions = append(functions, function)
			}
		case "toolBindings":
			binding, _ := item.(map[string]any)
			if function, ok := binding["function"].(string); ok {
				functions = append(functions, function)
			}
		}
	}
	return functions
}
