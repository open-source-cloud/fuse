package ai

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// The part of a workflow schema that an agent may write (ADR-0112). It is a list of what is allowed:
// a field that is not here, such as a trigger or a notice, is refused, also one that Fuse gets later.

const (
	maxWorkflowNodes = 50
	maxWorkflowEdges = 200
	// maxWorkflowDescription is what fits in the metadata of a schema.
	maxWorkflowDescription = 1000
	// maxWorkflowLoop is the most iterations of a loop that run at the same time.
	maxWorkflowLoop = 10
	// triggerFunction is the first node of every workflow of an agent.
	triggerFunction = "fuse/pkg/debug/nil"

	mappingSchema = "schema"
	mappingFlow   = "flow"

	// Metadata of the schemas agents write.
	metadataAgent       = "writtenByAgentOf"
	metadataDescription = "description"
	metadataDigest      = "agentDigest"
)

var (
	workflowName    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,49}$`)
	errWorkflowName = errors.New("name must have 1 to 50 lower case letters, digits or -")

	// errTakenOver is what the model reads about a workflow that is not as it wrote it.
	errTakenOver = errors.New("a person changed this workflow, so it is theirs now: save yours under another name")
)

type (
	workflowDoc struct {
		Name        string         `json:"name"`
		Description string         `json:"description,omitempty"`
		Nodes       []workflowNode `json:"nodes"`
		Edges       []workflowEdge `json:"edges"`
	}
	workflowNode struct {
		ID       string `json:"id"`
		Function string `json:"function"`
	}
	workflowEdge struct {
		ID          string             `json:"id"`
		From        string             `json:"from"`
		To          string             `json:"to"`
		Conditional *workflowCondition `json:"conditional,omitempty"`
		Input       []workflowMapping  `json:"input,omitempty"`
		OnError     bool               `json:"onError,omitempty"`
	}
	workflowCondition struct {
		Name       string `json:"name"`
		Type       string `json:"type,omitempty"`
		Value      any    `json:"value,omitempty"`
		Expression string `json:"expression,omitempty"`
	}
	workflowMapping struct {
		Source   string `json:"source"`
		Variable string `json:"variable,omitempty"`
		Value    any    `json:"value,omitempty"`
		MapTo    string `json:"mapTo"`
	}

	// storedSchema is a workflow schema as an agent saves it.
	storedSchema struct {
		ID       string            `json:"id"`
		Name     string            `json:"name"`
		Nodes    []workflowNode    `json:"nodes"`
		Edges    []workflowEdge    `json:"edges"`
		Metadata map[string]string `json:"metadata"`
		Timeout  map[string]any    `json:"timeout"`
		// OnFailure has an empty list: the agent handles a failed run, so nobody gets a notice of it. A
		// workflow that was turned on has none, and then the engine sends its usual notices.
		OnFailure *storedNotices `json:"onFailure,omitempty"`
		// Trigger is there only after a person approved it.
		Trigger *storedTrigger `json:"triggerConfig,omitempty"`
	}
	storedNotices struct {
		Notify []any `json:"notify"`
	}
)

// workflowGuide teaches the model the format.
const workflowGuide = `Save a workflow you can run now and again later, or a new version of it under the same name. ` +
	`Use one for work with many items, several steps in a fixed order, or that will be repeated. It only runs when you run it.
nodes: {id, function}. The first node is the trigger, with function fuse/pkg/debug/nil; the input of a run comes out of it. ` +
	`Find functions with workflow_steps.
edges: {id, from, to, input, conditional, onError}. Every other node needs an edge that leads to it, and edges make no circle. ` +
	`input fills the inputs of the node "to": {"source":"schema","value":5,"mapTo":"x"} for a fixed value, ` +
	`{"source":"flow","variable":"nodeId.output","mapTo":"x"} for an output of an earlier node, "start.field" for the input of the run. ` +
	`An edge with onError true is followed when "from" fails.
Choose with fuse/pkg/logic/if: input expression "total > 10" plus an input named total, and edges with ` +
	`"conditional":{"name":"if-true","value":true} and {"name":"if-false","value":false}.
Repeat with system/foreach: input items (a list) and concurrency (up to 10), an edge with "conditional":{"name":"each","value":"each"} to the first ` +
	`node of the loop, which reads "loopId.item", and one with {"name":"done","value":"done"} to what comes after, which reads "loopId.results". ` +
	`The path of an item just ends.
Example: {"name":"check-sites","nodes":[{"id":"start","function":"fuse/pkg/debug/nil"},{"id":"loop","function":"system/foreach"},` +
	`{"id":"get","function":"fuse/pkg/http/request"},{"id":"end","function":"fuse/pkg/debug/nil"}],"edges":[` +
	`{"id":"e1","from":"start","to":"loop","input":[{"source":"flow","variable":"start.sites","mapTo":"items"}]},` +
	`{"id":"e2","from":"loop","to":"get","conditional":{"name":"each","value":"each"},"input":[{"source":"flow","variable":"loop.item","mapTo":"url"}]},` +
	`{"id":"e3","from":"loop","to":"end","conditional":{"name":"done","value":"done"}}]}
The answer says what is wrong when it was not saved. warnings say what will not work as written.`

func workflowParameters() map[string]any {
	object := func(required []string, properties map[string]any) map[string]any {
		return map[string]any{"type": jsonTypeObject, "properties": properties, "required": required}
	}
	list := func(items map[string]any) map[string]any {
		return map[string]any{"type": jsonTypeArray, "items": items}
	}
	anyValue := map[string]any{"description": "Any JSON value"}
	return map[string]any{
		"name":        map[string]any{"type": "string", "description": "Lower case letters, digits and -"},
		"description": map[string]any{"type": "string", "description": "What it does and what input a run takes"},
		"nodes":       list(object([]string{"id", "function"}, map[string]any{"id": textType, "function": textType})),
		"edges": list(object([]string{"id", "from", "to"}, map[string]any{
			"id": textType, "from": textType, "to": textType, "onError": map[string]any{"type": "boolean"},
			"conditional": object([]string{"name"}, map[string]any{"name": textType, "value": anyValue}),
			"input": list(object([]string{"source", "mapTo"}, map[string]any{
				"source":   map[string]any{"type": "string", "enum": []string{mappingSchema, mappingFlow}},
				"variable": textType, "value": anyValue, "mapTo": textType,
			})),
		})),
	}
}

// decodeStrict refuses fields the target does not have.
func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func decodeWorkflow(args map[string]any) (*workflowDoc, error) {
	data, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	doc := &workflowDoc{}
	if err := decodeStrict(data, doc); err != nil {
		return nil, fmt.Errorf("%w; a workflow of yours only has the fields of the tool", err)
	}
	return doc, nil
}

// check returns what the agent may not write. What Fuse refuses in any workflow is checked later.
func (d *workflowDoc) check(steps map[string]workflowStep) []string {
	c := &workflowDocCheck{steps: steps, nodes: make(map[string]workflowStep, len(d.Nodes))}
	if !workflowName.MatchString(d.Name) {
		c.add("%s", errWorkflowName)
	}
	if utf8.RuneCountInString(d.Description) > maxWorkflowDescription {
		c.add("description has more than %d characters", maxWorkflowDescription)
	}
	if len(d.Nodes) < 2 || len(d.Nodes) > maxWorkflowNodes || len(d.Edges) > maxWorkflowEdges {
		c.add("a workflow has 2 to %d nodes and up to %d edges", maxWorkflowNodes, maxWorkflowEdges)
		return c.problems
	}
	if hasReference(plainValue(d)) {
		c.add("{{secret:...}} and {{credential:...}} are not allowed: a function that needs an account has it filled in already")
	}
	c.checkNodes(d)
	entered := make(map[string]bool, len(d.Nodes))
	next := make(map[string][]string, len(d.Nodes))
	for i := range d.Edges {
		edge := &d.Edges[i]
		c.checkEdge(i, edge)
		entered[edge.To] = true
		next[edge.From] = append(next[edge.From], edge.To)
	}
	if entered[d.Nodes[0].ID] {
		c.add("no edge can lead to the first node %q", d.Nodes[0].ID)
	}
	for _, node := range d.Nodes[1:] {
		if !entered[node.ID] {
			c.add("no edge leads to node %q", node.ID)
		}
	}
	if hasCircle(next) {
		c.add("the edges make a circle, which could run without end: repeat with %s", system.ForEachFullFunctionID)
	}
	return c.problems
}

type workflowDocCheck struct {
	steps    map[string]workflowStep
	nodes    map[string]workflowStep // by node id, only the ones with a known function
	problems []string
}

func (c *workflowDocCheck) add(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

func (c *workflowDocCheck) checkNodes(d *workflowDoc) {
	seen := make(map[string]bool, len(d.Nodes))
	for i, node := range d.Nodes {
		if node.ID == "" || seen[node.ID] {
			c.add("nodes[%d]: id %q is empty or used twice", i, node.ID)
		}
		seen[node.ID] = true
		if i == 0 && node.Function != triggerFunction {
			c.add("nodes[0]: the first node is the trigger, so its function is %s", triggerFunction)
		}
		step, ok := c.steps[node.Function]
		if !ok {
			c.add("nodes[%d]: you cannot use the function %q; workflow_steps lists the ones you can", i, node.Function)
			continue
		}
		c.nodes[node.ID] = step
	}
}

func (c *workflowDocCheck) checkEdge(i int, edge *workflowEdge) {
	step, known := c.nodes[edge.To]
	properties, _ := step.parameters["properties"].(map[string]any)
	for j, m := range edge.Input {
		at := fmt.Sprintf("edges[%d].input[%d]", i, j)
		if m.Source != mappingSchema && m.Source != mappingFlow {
			c.add("%s: source must be %s or %s", at, mappingSchema, mappingFlow)
		}
		if !known {
			continue
		}
		if _, isBound := step.bound[m.MapTo]; isBound {
			c.add("%s: %q is filled in already, leave it out", at, m.MapTo)
			continue
		}
		if _, offered := properties[m.MapTo]; !offered && !step.openInputs {
			c.add("%s: the function has no input %q that you can fill", at, m.MapTo)
			continue
		}
		if step.functionID == system.ForEachFullFunctionID && m.MapTo == "concurrency" {
			if n, ok := toInt(m.Value); m.Source != mappingSchema || !ok || n < 1 || n > maxWorkflowLoop {
				c.add("%s: concurrency must be a fixed number from 1 to %d", at, maxWorkflowLoop)
			}
		}
	}
}

// hasReference reports whether a text anywhere in a JSON value names a secret or a credential.
func hasReference(value any) bool {
	switch v := value.(type) {
	case string:
		return secrets.HasSecretRef(v) || secrets.HasCredentialRef(v)
	case []any:
		return slices.ContainsFunc(v, hasReference)
	case map[string]any:
		for key, item := range v {
			if hasReference(key) || hasReference(item) {
				return true
			}
		}
	}
	return false
}

// hasCircle reports whether following the edges can come back to a node.
func hasCircle(next map[string][]string) bool {
	const visiting, done = 1, 2
	state := make(map[string]int, len(next))
	var visit func(node string) bool
	visit = func(node string) bool {
		state[node] = visiting
		for _, to := range next[node] {
			if state[to] == visiting || (state[to] == 0 && visit(to)) {
				return true
			}
		}
		state[node] = done
		return false
	}
	for node := range next {
		if state[node] == 0 && visit(node) {
			return true
		}
	}
	return false
}

// --- Bound inputs ---

// fillBindings replaces the names of the steps with their functions, and adds the inputs the node
// filled in to every edge that leads to them.
func (d *workflowDoc) fillBindings(steps map[string]workflowStep) {
	bound := make(map[string]map[string]any)
	for i := range d.Nodes {
		step := steps[d.Nodes[i].Function]
		d.Nodes[i].Function = step.functionID
		bound[d.Nodes[i].ID] = step.bound
	}
	for i := range d.Edges {
		edge := &d.Edges[i]
		values := bound[edge.To]
		for _, name := range sortedNames(values) {
			edge.Input = append(edge.Input, workflowMapping{Source: mappingSchema, Value: values[name], MapTo: name})
		}
	}
}

func sortedNames(values map[string]any) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// hideBindings is the way back. A node whose filled in inputs are not the ones of a step anymore stays
// as it is, and then check refuses it.
func (d *workflowDoc) hideBindings(steps map[string]workflowStep) {
	names := make([]string, 0, len(steps))
	for name, step := range steps {
		if len(step.bound) > 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for i := range d.Nodes {
		node := &d.Nodes[i]
		for _, name := range names {
			if step := steps[name]; step.functionID == node.Function && d.hide(node.ID, step) {
				node.Function = name
				break
			}
		}
	}
}

// hide takes the inputs of step off the edges that lead to a node, when all of them have these inputs.
func (d *workflowDoc) hide(nodeID string, step workflowStep) bool {
	for _, edge := range d.Edges {
		if edge.To != nodeID {
			continue
		}
		given := make(map[string]any, len(edge.Input))
		for _, m := range edge.Input {
			if m.Source == mappingSchema {
				given[m.MapTo] = m.Value
			}
		}
		if !step.fills(given) {
			return false
		}
	}
	for i := range d.Edges {
		if d.Edges[i].To != nodeID {
			continue
		}
		d.Edges[i].Input = slices.DeleteFunc(slices.Clone(d.Edges[i].Input), func(m workflowMapping) bool {
			value, isBound := step.bound[m.MapTo]
			return isBound && m.Source == mappingSchema && reflect.DeepEqual(plainValue(m.Value), plainValue(value))
		})
	}
	return true
}

// --- Saving ---

// encode returns the schema to save. The digest tells later whether somebody else changed it.
func (w *workflowWriter) encode(id string, doc *workflowDoc) ([]byte, error) {
	full := workflowDoc{Name: doc.Name, Description: doc.Description, Nodes: slices.Clone(doc.Nodes), Edges: slices.Clone(doc.Edges)}
	for i := range full.Edges {
		full.Edges[i].Input = slices.Clone(full.Edges[i].Input)
	}
	full.fillBindings(w.steps)
	stored := storedSchema{
		ID: id, Name: full.Name, Nodes: full.Nodes, Edges: full.Edges,
		Metadata:  map[string]string{metadataAgent: w.schemaID, metadataDescription: full.Description},
		Timeout:   map[string]any{"total": w.config.timeout.String()},
		OnFailure: &storedNotices{Notify: []any{}},
	}
	return stored.sign()
}

// sign adds the digest and returns the schema to save.
func (s storedSchema) sign() ([]byte, error) {
	s.Metadata = maps.Clone(s.Metadata)
	s.Metadata[metadataDigest] = s.digest()
	return json.Marshal(s)
}

// digest covers everything but itself. Empty values count as missing ones, since the engine leaves
// them out when it saves a schema.
func (s storedSchema) digest() string {
	s.Metadata = maps.Clone(s.Metadata)
	delete(s.Metadata, metadataDigest)
	maps.DeleteFunc(s.Metadata, func(_, value string) bool { return value == "" })
	s.Edges = slices.Clone(s.Edges)
	for i := range s.Edges {
		if len(s.Edges[i].Input) == 0 {
			s.Edges[i].Input = nil
		}
	}
	b, _ := json.Marshal(plainValue(s)) // it came from JSON
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// readStored reads a saved schema. It returns errTakenOver when it is not as the engine saved it for an
// agent, so an agent never writes over the work of a person, nor runs it.
func readStored(schema []byte) (*storedSchema, error) {
	var stored storedSchema
	if err := decodeStrict(schema, &stored); err != nil || stored.Metadata[metadataDigest] != stored.digest() {
		return nil, errTakenOver
	}
	return &stored, nil
}

func decodeStored(schema []byte) (*workflowDoc, error) {
	stored, err := readStored(schema)
	if err != nil {
		return nil, err
	}
	return &workflowDoc{Name: stored.Name, Description: stored.Metadata[metadataDescription], Nodes: stored.Nodes, Edges: stored.Edges}, nil
}
