package testset

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	nilFunction = "fuse/pkg/debug/nil"
	// startNode triggers the small workflow that tests a single step.
	startNode = "test-input"
	startEdge = "test-edge"
)

// plan is everything a run needs besides its examples. It is stored when the run starts, so later
// changes to the workflow or the test set do not reach a run in progress.
type plan struct {
	// Schema is the workflow with the overrides applied.
	Schema      internalworkflow.GraphSchema `json:"schema"`
	Step        string                       `json:"step,omitempty"`
	Checks      []Check                      `json:"checks"`
	Mocks       Mocks                        `json:"mocks,omitempty"`
	Overrides   []Override                   `json:"overrides,omitempty"`
	Environment string                       `json:"environment,omitempty"`
	Concurrency int                          `json:"concurrency"`
}

// check reports what would make every example fail, so a run with a mistake does not start.
func (p *plan) check(graph *internalworkflow.Graph) error {
	if p.Step != "" {
		node, err := graph.FindNode(p.Step)
		if err != nil {
			return invalid("the workflow has no step %q", p.Step)
		}
		if !isSafe(node.FunctionID()) {
			return invalid("step %q runs %s, which a test does not call. Test the whole workflow with a mock for this step instead", p.Step, node.FunctionID())
		}
	}
	for _, c := range p.Checks {
		stepID, _ := c.locate(p.Step)
		if _, err := graph.FindNode(stepID); err != nil {
			return invalid("check %q reads step %q, which the workflow does not have", c.Name, stepID)
		}
	}
	for stepID := range p.Mocks {
		if _, err := graph.FindNode(stepID); err != nil {
			return invalid("there is a mock for step %q, which the workflow does not have", stepID)
		}
	}
	return nil
}

// override replaces an input of a step on every edge that leads to it.
func override(schema *internalworkflow.GraphSchema, graph *internalworkflow.Graph, o Override) error {
	node, err := graph.FindNode(o.Step)
	if err != nil {
		return invalid("override: the workflow has no step %q", o.Step)
	}
	if o.Value == nil {
		return invalid("override: step %q, input %q: value is required", o.Step, o.Input)
	}
	metadata := node.FunctionMetadata()
	if metadata == nil {
		return fmt.Errorf("step %q has no metadata", o.Step)
	}
	parameter, known := metadata.Input.Parameters[o.Input]
	if o.Input == "" || (!known && !metadata.Input.CustomParameters) {
		return invalid("override: %s has no input %q", node.FunctionID(), o.Input)
	}
	if known {
		if err := internalworkflow.ValidateInputMapping(&parameter, o.Value); err != nil {
			return invalid("override: step %q, input %q: %s", o.Step, o.Input, err)
		}
	}
	found := false
	for _, edge := range schema.Edges {
		if edge.To != o.Step {
			continue
		}
		found = true
		edge.Input = slices.DeleteFunc(edge.Input, func(m internalworkflow.InputMapping) bool { return m.MapTo == o.Input })
		edge.Input = append(edge.Input, internalworkflow.InputMapping{Source: internalworkflow.SourceSchema, Value: o.Value, MapTo: o.Input})
	}
	if !found {
		return invalid("override: no edge leads to step %q, so its inputs cannot be replaced", o.Step)
	}
	return nil
}

// forExample returns the workflow to run for an example, and the input that triggers it.
func (p *plan) forExample(graph *internalworkflow.Graph, input map[string]any) (*internalworkflow.GraphSchema, map[string]any, error) {
	if p.Step == "" {
		schema := p.Schema.Clone()
		return &schema, input, nil
	}
	return p.singleStep(graph, input)
}

// singleStep builds a workflow with only the tested step. What the workflow fixes for the step, such as
// the prompt, the model or a credential, stays. The example gives the rest.
func (p *plan) singleStep(graph *internalworkflow.Graph, input map[string]any) (*internalworkflow.GraphSchema, map[string]any, error) {
	node, err := graph.FindNode(p.Step)
	if err != nil {
		return nil, nil, err
	}
	overridden := map[string]bool{}
	for _, o := range p.Overrides {
		if o.Step == p.Step {
			overridden[o.Input] = true
		}
	}
	parameters := node.FunctionMetadata().Input
	mappings := map[string]internalworkflow.InputMapping{}
	for _, name := range slices.Sorted(maps.Keys(input)) {
		if _, known := parameters.Parameters[name]; !known && !parameters.CustomParameters {
			return nil, nil, fmt.Errorf("%s has no input %q", node.FunctionID(), name)
		}
		if !overridden[name] {
			mappings[name] = internalworkflow.InputMapping{Source: internalworkflow.SourceFlow, Variable: startNode + "." + name, MapTo: name}
		}
	}
	for _, edge := range p.Schema.Edges {
		if edge.To != p.Step {
			continue
		}
		for _, m := range edge.Input {
			_, given := input[m.MapTo]
			if m.Source == internalworkflow.SourceFlow || (given && !overridden[m.MapTo]) {
				continue
			}
			if other, ok := mappings[m.MapTo]; ok && !reflect.DeepEqual(other, m) {
				return nil, nil, fmt.Errorf("the edges to step %q set different values for %q: give it in the example or in an override", p.Step, m.MapTo)
			}
			mappings[m.MapTo] = m
		}
	}
	for _, name := range slices.Sorted(maps.Keys(parameters.Parameters)) {
		parameter := parameters.Parameters[name]
		if _, given := mappings[name]; !given && parameter.Required && parameter.Default == nil {
			return nil, nil, fmt.Errorf("the example does not give the input %q", name)
		}
	}

	schema := &internalworkflow.GraphSchema{ID: p.Schema.ID, Name: p.Schema.Name, SpendLimit: p.Schema.SpendLimit}
	for _, n := range p.Schema.Nodes {
		if n.ID == p.Step {
			step := n.Clone()
			step.Merge = nil
			step.Undo = nil
			schema.Nodes = []*internalworkflow.NodeSchema{{ID: startNode, Function: nilFunction}, step}
		}
	}
	edge := &internalworkflow.EdgeSchema{ID: startEdge, From: startNode, To: p.Step}
	for _, name := range slices.Sorted(maps.Keys(mappings)) {
		edge.Input = append(edge.Input, mappings[name])
	}
	schema.Edges = []*internalworkflow.EdgeSchema{edge}
	return schema, input, nil
}

// mocksFor joins the mocks of the test set with the ones of an example, which win.
func (p *plan) mocksFor(e *Example) Mocks {
	mocks := make(Mocks, len(p.Mocks)+len(e.Mocks))
	maps.Copy(mocks, p.Mocks)
	maps.Copy(mocks, e.Mocks)
	return mocks
}

const agentFunction = "fuse/pkg/ai/agent"

// safeFunctions are the only functions a test calls. They compute, ask a model or read a file of the
// engine, and change nothing. A function that is not listed needs a mock, so a new one is never called
// by accident. Before adding one, check that no input makes it write, send or call another service.
var safeFunctions = map[string]bool{
	"fuse/pkg/ai/chat":             true,
	"fuse/pkg/ai/classify":         true,
	"fuse/pkg/ai/decide":           true,
	"fuse/pkg/ai/extract":          true,
	"fuse/pkg/ai/transform":        true,
	agentFunction:                  true, // see checkAgent
	"fuse/pkg/archive/zip-read":    true,
	"fuse/pkg/data/aggregate":      true,
	"fuse/pkg/data/compare":        true,
	"fuse/pkg/data/concat":         true,
	"fuse/pkg/data/convert":        true,
	"fuse/pkg/data/explode":        true,
	"fuse/pkg/data/fill":           true,
	"fuse/pkg/data/filter":         true,
	"fuse/pkg/data/join":           true,
	"fuse/pkg/data/map":            true,
	"fuse/pkg/data/merge":          true,
	"fuse/pkg/data/model":          true,
	"fuse/pkg/data/pick":           true,
	"fuse/pkg/data/pivot":          true,
	"fuse/pkg/data/sample":         true,
	"fuse/pkg/data/slice":          true,
	"fuse/pkg/data/sort":           true,
	"fuse/pkg/data/transform":      true,
	"fuse/pkg/data/unique":         true,
	"fuse/pkg/data/unpivot":        true,
	"fuse/pkg/data/validate":       true,
	"fuse/pkg/data/window":         true,
	"fuse/pkg/debug/fail":          true,
	nilFunction:                    true,
	"fuse/pkg/debug/print":         true,
	"fuse/pkg/fiscal/read-any-xml": true,
	"fuse/pkg/fiscal/read-xml":     true,
	"fuse/pkg/logic/if":            true,
	"system/start":                 true,
	"fuse/pkg/logic/rand":          true,
	"fuse/pkg/logic/sum":           true,
	"fuse/pkg/logic/timer":         true,
	"fuse/pkg/pdf/info":            true,
	"fuse/pkg/pdf/to-markdown":     true, // see writesFile
	"fuse/pkg/pdf/to-text":         true, // see writesFile
	"fuse/pkg/sheet/csv-read":      true,
	"fuse/pkg/sheet/xlsx-read":     true,
	"fuse/pkg/sheet/xlsx-sheets":   true,
	"fuse/pkg/stats/correlation":   true,
	"fuse/pkg/stats/describe":      true,
	"fuse/pkg/stats/histogram":     true,
	"fuse/pkg/stats/matrix":        true,
	"fuse/pkg/stats/optimize":      true,
	"fuse/pkg/stats/outliers":      true,
	"fuse/pkg/stats/predict":       true,
	"fuse/pkg/stats/regression":    true,
	"fuse/pkg/stats/t-test":        true,
}

func isSafe(functionID string) bool { return safeFunctions[functionID] }

// fileInputs name the input that makes a safe function write a file instead of answering. The data and
// statistics steps and csv-read are not here: they write with output "file" (see writesFile), and an agent never gets that input.
var fileInputs = map[string]string{
	"fuse/pkg/pdf/to-markdown": "output",
	"fuse/pkg/pdf/to-text":     "output",
}

func writesFile(functionID string, args map[string]any) bool {
	rowSteps := strings.HasPrefix(functionID, "fuse/pkg/data/") || strings.HasPrefix(functionID, "fuse/pkg/stats/")
	if args["output"] == "file" && (rowSteps || functionID == "fuse/pkg/sheet/csv-read") {
		return true
	}
	name, can := fileInputs[functionID]
	return can && args[name] != nil && args[name] != ""
}

// slowTools are safe functions that an agent leaves to the engine (ADR-0071). A test has no engine
// that would run them and wake the agent.
var slowTools = map[string]bool{
	"fuse/pkg/fiscal/read-any-xml": true,
	"fuse/pkg/logic/timer":         true,
}

var errAgentTools = errors.New("in a test, an agent can only use tools without effects: list them in allowedTools, without mcpServers, toolBindings, agents and workflows, or give the step a mock")

// checkAgent refuses an agent that could act on the outside world through a tool. Without allowedTools
// an agent gets every tool of the engine.
func checkAgent(args map[string]any) error {
	for _, name := range []string{"mcpServers", "toolBindings", "agents"} {
		if !isEmptyList(args[name]) {
			return errAgentTools
		}
	}
	if args["workflows"] != nil {
		return errAgentTools
	}
	input, err := workflow.NewFunctionInputWith(args)
	if err != nil {
		return err
	}
	tools := input.GetAnySliceOrDefault("allowedTools", nil)
	if len(tools) == 0 {
		return errAgentTools
	}
	for _, tool := range tools {
		id, _ := tool.(string)
		if _, writes := fileInputs[id]; !isSafe(id) || writes || slowTools[id] || id == agentFunction {
			return fmt.Errorf("%w (%v)", errAgentTools, tool)
		}
	}
	return nil
}

// isEmptyList is only true for values that surely name nothing.
func isEmptyList(v any) bool {
	if v == nil {
		return true
	}
	list, ok := v.([]any)
	return ok && len(list) == 0
}
