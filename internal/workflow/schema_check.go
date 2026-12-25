package workflow

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/open-source-cloud/fuse/internal/packages"
)

// This file has the checks of a save. Each one reports all of its problems, where a save stops at
// the first.

// index finds the nodes by id, and warns about ids used twice.
func (c *schemaChecker) index() {
	c.nodes = make(map[string]*NodeSchema, len(c.schema.Nodes))
	c.functions = make(map[string]*packages.FunctionMetadata, len(c.schema.Nodes))
	for i, node := range c.schema.Nodes {
		if node == nil || node.ID == "" {
			continue
		}
		if _, taken := c.nodes[node.ID]; taken {
			c.warn(ProblemDuplicateID, fmt.Sprintf("nodes[%d].id", i), "node id %q is used more than once, so only one of the nodes runs", node.ID)
		}
		c.nodes[node.ID] = node
	}
	edges := make(map[string]bool, len(c.schema.Edges))
	for i, edge := range c.schema.Edges {
		if edge == nil || edge.ID == "" {
			continue
		}
		if edges[edge.ID] {
			c.warn(ProblemDuplicateID, fmt.Sprintf("edges[%d].id", i), "edge id %q is used more than once", edge.ID)
		}
		edges[edge.ID] = true
	}
}

// checkRules applies the validate tags of the schema types.
func (c *schemaChecker) checkRules() {
	validate := validator.New(validator.WithRequiredStructEnabled())
	validate.RegisterTagNameFunc(jsonName)
	var failures validator.ValidationErrors
	if err := validate.Struct(c.schema); errors.As(err, &failures) {
		for _, failure := range failures {
			_, path, _ := strings.Cut(failure.Namespace(), ".") // drops the name of the Go type
			c.fail(ProblemInvalidValue, path, "%s", ruleMessage(failure))
		}
	} else if err != nil {
		c.fail(ProblemInvalidValue, "", "%s", err)
	}
	if c.schema.Nodes != nil && len(c.schema.Nodes) == 0 {
		c.fail(ProblemInvalidValue, "nodes", "needs at least one node; the first one is the trigger")
	}
	if c.schema.Edges != nil && len(c.schema.Edges) == 0 {
		c.fail(ProblemInvalidValue, "edges", "needs at least one edge")
	}
}

func ruleMessage(failure validator.FieldError) string {
	unit := ""
	if failure.Kind() == reflect.String {
		unit = " characters"
	}
	switch failure.Tag() {
	case "required":
		return "is required"
	case "oneof":
		return fmt.Sprintf("must be one of %s, not %q", strings.Join(strings.Fields(failure.Param()), ", "), fmt.Sprint(failure.Value()))
	case "min", "gte":
		return fmt.Sprintf("must be at least %s%s", failure.Param(), unit)
	case "max", "lte":
		return fmt.Sprintf("must be at most %s%s", failure.Param(), unit)
	default:
		return fmt.Sprintf("does not follow the rule %s=%s", failure.Tag(), failure.Param())
	}
}

// checkEdgeEnds checks that edges join nodes that exist, and keeps the ones that do.
func (c *schemaChecker) checkEdgeEnds() {
	for i, edge := range c.schema.Edges {
		if edge == nil {
			continue
		}
		path := fmt.Sprintf("edges[%d]", i)
		from, to := c.checkEdgeEnd(path+".from", edge.From), c.checkEdgeEnd(path+".to", edge.To)
		if from && to {
			c.edges = append(c.edges, checkedEdge{EdgeSchema: edge, path: path})
		}
	}
}

func (c *schemaChecker) checkEdgeEnd(path, nodeID string) bool {
	if _, exists := c.nodes[nodeID]; exists {
		return true
	}
	c.fail(ProblemUnknownNode, path, "node %q does not exist", nodeID)
	return false
}

// checkFunctions checks that the engine has the function of each node.
func (c *schemaChecker) checkFunctions() {
	if c.lookups.Function == nil {
		return
	}
	for i, node := range c.schema.Nodes {
		if node == nil || node.Function == "" {
			continue
		}
		metadata, err := c.lookups.Function(node.Function)
		if err != nil {
			c.fail(ProblemUnknownFunction, fmt.Sprintf("nodes[%d].function", i), "function %q: %s", node.Function, err)
			continue
		}
		c.functions[node.ID] = metadata
	}
}

// checkStaticInputs reports the mappings CheckStaticInputs refuses.
func (c *schemaChecker) checkStaticInputs() {
	for i, edge := range c.schema.Edges {
		if edge == nil || c.nodes[edge.To] == nil {
			continue
		}
		for j, mapping := range edge.Input {
			if err := checkStaticMapping(c.nodes[edge.To].Function, mapping); err != nil {
				c.fail(ProblemInputNotAllowed, fmt.Sprintf("edges[%d].input[%d]", i, j), "%s", err)
			}
		}
	}
}

// checkChat reports the chat block that CheckChat refuses.
func (c *schemaChecker) checkChat() {
	if err := c.schema.CheckChat(); err != nil {
		c.fail(ProblemInvalidChat, "chat", "%s", err)
	}
}

// checkQueueing reports the priority and the debounce that a save refuses.
func (c *schemaChecker) checkQueueing() {
	if err := c.schema.CheckPriority(); err != nil {
		c.fail(ProblemInvalidQueueing, "concurrency.priority", "%s", err)
	}
	if err := c.schema.CheckDebounce(); err != nil {
		c.fail(ProblemInvalidQueueing, "debounce", "%s", err)
	}
}

// checkRunMetadata reports the runMetadata that CheckRunMetadata refuses.
func (c *schemaChecker) checkRunMetadata() {
	if err := c.schema.CheckRunMetadata(); err != nil {
		c.fail(ProblemInvalidMetadata, "runMetadata", "%s", err)
	}
}

// checkA2A reports the a2a block that CheckA2A refuses.
func (c *schemaChecker) checkA2A() {
	if err := c.schema.CheckA2A(); err != nil {
		c.fail(ProblemInvalidA2A, "a2a", "%s", err)
	}
}

// checkContracts reports the input, output or webhook that a save refuses.
func (c *schemaChecker) checkContracts() error {
	check := c.lookups.Contracts
	if check == nil {
		check = (*GraphSchema).CheckContract
	}
	err := check(c.schema)
	if errors.Is(err, ErrInvalidContract) {
		c.fail(ProblemInvalidContract, "", "%s", err)
		return nil
	}
	return err
}

// checkScheduleInput reports the cron input that CheckScheduleInput refuses.
func (c *schemaChecker) checkScheduleInput() {
	if err := c.schema.TriggerConfig.CheckScheduleInput(); err != nil {
		c.fail(ProblemInvalidTrigger, "triggerConfig.cron.input", "%s", err)
	}
}
