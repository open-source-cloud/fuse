package workflow

import (
	"fmt"
	"maps"

	"github.com/open-source-cloud/fuse/internal/condition"
	"github.com/open-source-cloud/fuse/pkg/store"
)

// EvaluateCondition evaluates an edge condition against the current workflow state
func EvaluateCondition(edge *EdgeCondition, aggregatedOutput *store.KV, currentNode *Node) (bool, error) {
	switch edge.Type {
	case ConditionExpression:
		return evaluateExpression(edge.Expression, aggregatedOutput, currentNode)
	case ConditionDefault:
		return true, nil
	case ConditionExact:
		return evaluateExactCondition(edge, aggregatedOutput, currentNode), nil
	default:
		// Empty type = legacy exact match (backward compatible)
		return evaluateExactCondition(edge, aggregatedOutput, currentNode), nil
	}
}

func evaluateExactCondition(edge *EdgeCondition, aggregatedOutput *store.KV, currentNode *Node) bool {
	metadata := currentNode.FunctionMetadata()
	if metadata == nil {
		return false
	}
	conditionalSource := metadata.Output.ConditionalOutputField
	conditionalValue := aggregatedOutput.Get(fmt.Sprintf("%s.%s", currentNode.ID(), conditionalSource))
	return edge.Value == conditionalValue
}

func evaluateExpression(expression string, aggregatedOutput *store.KV, currentNode *Node) (bool, error) {
	// Build environment with all node outputs as top-level keys
	env := make(map[string]any)
	maps.Copy(env, aggregatedOutput.Raw())

	// Add node-scoped shorthand: "output" maps to the current node's output data
	if nodeData, ok := aggregatedOutput.Raw()[currentNode.ID()]; ok {
		if nodeMap, ok := nodeData.(map[string]any); ok {
			env["output"] = nodeMap
		}
	}
	if _, exists := env["output"]; !exists {
		env["output"] = make(map[string]any)
	}

	return condition.EvalBool(expression, env)
}
