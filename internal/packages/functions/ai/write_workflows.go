package ai

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Workflows an agent writes (ADR-0112). With the workflows input, an agent saves workflows of its own,
// runs them, reads what happened in a run, and corrects them. A step of such a workflow can only be
// something the agent may already use as a tool, or a step that has no effect outside, so writing
// workflows never gives a model, or a text it read, more power than its node has.

// Tools with which an agent handles its workflows.
const (
	toolWorkflowSteps  = "workflow_steps"
	toolWorkflowSave   = "workflow_save"
	toolWorkflowList   = "workflow_list"
	toolWorkflowRead   = "workflow_read"
	toolWorkflowRun    = "workflow_run"
	toolWorkflowRuns   = "workflow_runs"
	toolWorkflowResult = "workflow_run_details"
	toolWorkflowDelete = "workflow_delete"

	// Only with turnOn in the workflows input.
	toolWorkflowTurnOn  = "workflow_turn_on"
	toolWorkflowTurnOff = "workflow_turn_off"
)

const (
	defaultWorkflowTimeout = 10 * time.Minute
	defaultWorkflowRuns    = 20
	maxWorkflowRuns        = 200
	// maxOwnWorkflows caps the workflows an agent keeps for one owner.
	maxOwnWorkflows = 20
	// maxListedRuns caps the runs the agent sees of one workflow.
	maxListedRuns = 20
	// maxShownText and maxShownItems cut what the agent reads of a run, which can be of any size.
	maxShownText  = 1000
	maxShownItems = 20
	// maxShownDepth cuts values nested deeper than this.
	maxShownDepth = 8
	// maxShownSteps caps the steps shown of a run: the first ones and the last ones.
	maxShownSteps = 60
	// ownWorkflowPrefix starts the ids of workflows that agents write.
	ownWorkflowPrefix = "agent-"
)

// ErrWorkflowsNotConfigured is returned when a node lets its agent write workflows but the engine has
// no store for them.
var ErrWorkflowsNotConfigured = errors.New("ai/agent: workflows are not available here")

type (
	// WorkflowStore is what an agent needs from the engine to keep and follow its workflows. Schemas
	// are the JSON of a workflow schema.
	WorkflowStore interface {
		// Check returns what is wrong with a schema. With an error among the problems a save fails.
		Check(id string, schema []byte) ([]WorkflowProblem, error)
		// Save stores a schema as the next version. comment says who wrote it.
		Save(id string, schema []byte, comment string) error
		// Find returns the schema saved under id, or nil.
		Find(id string) ([]byte, error)
		// List returns the workflows whose ids start with prefix.
		List(prefix string) ([]StoredWorkflow, error)
		// Delete removes a workflow. Its versions and runs stay.
		Delete(id string) error
		// Runs returns the latest runs of a workflow in an environment, newest first.
		Runs(id, environment string, limit int) ([]WorkflowRun, error)
		// Run returns a run with its steps, or nil.
		Run(runID string) (*WorkflowRunDetails, error)
	}
	// WorkflowProblem is one thing wrong with a schema.
	WorkflowProblem struct {
		Error   bool // a save refuses it; otherwise the workflow does not run as written
		Path    string
		Message string
	}
	// StoredWorkflow is a workflow in a list.
	StoredWorkflow struct {
		ID, Name string
	}
	// WorkflowRun is one run in a list.
	WorkflowRun struct {
		ID, Status, Error string
		StartedAt         time.Time
	}
	// WorkflowRunDetails is a run with the steps it took.
	WorkflowRunDetails struct {
		SchemaID, Environment, Status, Error string
		// Input is what the run started with. HasInput is false when it is not known.
		Input    map[string]any
		HasInput bool
		Steps    []WorkflowStepRun
	}
	// WorkflowStepRun is one step of a run.
	WorkflowStepRun struct {
		Node, Status, Error string
		Input, Output       map[string]any
	}
)

// workflowsConfig is the workflows input of the node.
type workflowsConfig struct {
	timeout time.Duration
	maxRuns int
	turnOn  *turnOnConfig // nil when nobody can be asked to turn a workflow on
}

// parseWorkflowsConfig reads the workflows input. It returns nil when the agent may not write workflows.
func parseWorkflowsConfig(input *workflow.FunctionInput) (*workflowsConfig, error) {
	raw := input.Get("workflows")
	if raw == nil {
		return nil, nil
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("workflows must be an object, such as {} or {\"timeout\": \"1h\"}")
	}
	c := &workflowsConfig{timeout: defaultWorkflowTimeout, maxRuns: defaultWorkflowRuns}
	for name, value := range object {
		switch name {
		case "timeout":
			text, _ := value.(string)
			d, err := time.ParseDuration(text)
			if err != nil || d <= 0 || d > maxAgentTimeout {
				return nil, fmt.Errorf("workflows.timeout must be a duration up to %s, such as 10m or 24h", maxAgentTimeout)
			}
			c.timeout = d
		case "maxRuns":
			n, ok := toInt(value)
			if !ok || n < 1 || n > maxWorkflowRuns {
				return nil, fmt.Errorf("workflows.maxRuns must be 1 to %d", maxWorkflowRuns)
			}
			c.maxRuns = n
		case "turnOn":
			var err error
			if c.turnOn, err = parseTurnOnConfig(value); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("workflows has no field %q; the fields are timeout, maxRuns and turnOn", name)
		}
	}
	return c, nil
}

// workflowWriter gives one agent run the tools for its own workflows.
type workflowWriter struct {
	store       WorkflowStore
	config      workflowsConfig
	schemaID    string // the workflow of the agent
	runID       string
	environment string
	prefix      string // of the ids of this owner's workflows
	steps       map[string]workflowStep
	secrets     []string // resolved credentials of the node, never shown to the model
	runs        int      // started by this run of the agent, restarts included
	turnOns     int      // approvals asked for, counted the same way
}

// ownerPrefix separates the workflows of each agent, environment and owner. The owner is the memory of
// the run or, without one, its conversation, so one person's agent never sees the workflows it wrote for another.
func ownerPrefix(environment, schemaID, memoryID, conversationID string) string {
	owner := []string{environment, schemaID, "all", ""}
	switch {
	case memoryID != "":
		owner = []string{environment, schemaID, "memory", memoryID}
	case conversationID != "":
		owner = []string{environment, schemaID, "conversation", conversationID}
	}
	b, _ := json.Marshal(owner) // texts always encode, and JSON keeps them apart
	sum := sha256.Sum256(b)
	return ownWorkflowPrefix + hex.EncodeToString(sum[:10]) + "-"
}

// addWorkflowTools offers the tools for workflows. It runs once the tools of the node are known,
// because they are what a workflow may use.
func (e *agentExecutor) addWorkflowTools(ctx context.Context) error {
	w := e.workflows
	if w == nil {
		return nil
	}
	if w.store == nil {
		return ErrWorkflowsNotConfigured
	}
	w.steps = e.workflowSteps()
	for _, bt := range e.bound {
		w.secrets = append(w.secrets, bt.secrets...)
	}
	for _, call := range e.saved.recorded {
		if call.Tool == toolWorkflowRun {
			w.runs++
		}
	}
	turnOn, err := e.addTurnOnTools(ctx)
	if err != nil {
		return err
	}
	tools := slices.Concat([]*agentTool{
		w.tool(toolWorkflowSteps, "List the functions a workflow of yours can use. Name some in functions to read their inputs and outputs. Do this before you write a workflow.",
			map[string]any{"functions": map[string]any{"type": jsonTypeArray, "items": textType, "description": "Functions to describe"}}, nil, w.describeSteps),
		w.tool(toolWorkflowSave, workflowGuide, workflowParameters(), []string{"name", "nodes", "edges"}, w.save),
		w.tool(toolWorkflowList, "List the workflows you wrote.", map[string]any{}, nil, w.list),
		w.tool(toolWorkflowRead, "Read a workflow you wrote, to correct it.", nameParameter, nameRequired, w.read),
		w.tool(toolWorkflowRuns, "List the latest runs of a workflow you wrote, newest first.", nameParameter, nameRequired, w.listRuns),
		w.tool(toolWorkflowResult, "Read what each step of a run got and gave, to find out why it failed or gave a wrong result. Long values are cut.",
			map[string]any{"runId": textType}, []string{"runId"}, w.runDetails),
		w.tool(toolWorkflowDelete, "Delete a workflow you wrote.", nameParameter, nameRequired, w.remove),
		w.runTool(),
	}, turnOn)
	for _, t := range tools {
		if e.findTool(t.name) != nil {
			return fmt.Errorf("workflows: the name %s is already used by a tool", t.name)
		}
		t.trace, t.saved = e.trace, e.saved
		e.offered = append(e.offered, t)
	}
	return nil
}

var (
	textType      = map[string]any{"type": "string"}
	nameParameter = map[string]any{"name": map[string]any{"type": "string", "description": "The name of the workflow"}}
	nameRequired  = []string{"name"}
)

func toolSchema(properties map[string]any, required []string) map[string]any {
	schema := map[string]any{"type": jsonTypeObject, "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// tool builds a tool that answers at once. All of them may run twice: saving again writes the same
// workflow as one more version.
func (w *workflowWriter) tool(name, description string, properties map[string]any, required []string, call func(map[string]any) (map[string]any, error)) *agentTool {
	return &agentTool{
		name: name, id: name, description: description, parameters: toolSchema(properties, required), repeatable: true,
		call: func(_ context.Context, _ string, args map[string]any) toolOutcome {
			data, err := call(offeredArguments(toolSchema(properties, required), args))
			if err != nil {
				return toolOutcome{err: scrubAll(err.Error(), w.secrets)}
			}
			data, _ = scrubData(data, w.secrets).(map[string]any)
			return toolOutcome{data: data}
		},
	}
}

func (w *workflowWriter) runTool() *agentTool {
	return &agentTool{
		name: toolWorkflowRun, id: toolWorkflowRun,
		description: "Run a workflow you wrote and wait for its end. It returns runId, status and the output of each node by its id, or why it failed. " +
			"To repeat a run after you corrected the workflow, give sameInputAs instead of input.",
		parameters: toolSchema(map[string]any{
			"name":        nameParameter["name"],
			"input":       map[string]any{"type": jsonTypeObject, "description": "What the first node gives to the others"},
			"sameInputAs": map[string]any{"type": "string", "description": "The runId of an earlier run whose input to use again"},
		}, nameRequired),
		slow: &slowCall{functionID: system.AgentWorkflowFullFunctionID, secrets: w.secrets, prepare: w.prepareRun},
		call: func(context.Context, string, map[string]any) toolOutcome { return toolOutcome{err: toolCrashed} }, // the engine runs it
	}
}

// --- What the tools do ---

func (w *workflowWriter) describeSteps(args map[string]any) (map[string]any, error) {
	names, _ := args["functions"].([]any)
	if len(names) == 0 {
		return map[string]any{"functions": slices.Sorted(maps.Keys(w.steps))}, nil
	}
	described := make([]any, 0, len(names))
	for _, name := range names {
		text, _ := name.(string)
		step, ok := w.steps[text]
		if !ok {
			described = append(described, map[string]any{"function": name, "error": "you cannot use this function"})
			continue
		}
		described = append(described, step.describe(text))
	}
	return map[string]any{"functions": described}, nil
}

func (w *workflowWriter) save(args map[string]any) (map[string]any, error) {
	doc, err := decodeWorkflow(args)
	if err != nil {
		return nil, fmt.Errorf("not saved: %w", err)
	}
	if problems := doc.check(w.steps); len(problems) > 0 {
		return notSaved(problems), nil
	}
	id := w.prefix + doc.Name
	before, err := w.mayWrite(id)
	if err != nil {
		return nil, err
	}
	schema, err := w.encode(id, doc)
	if err != nil {
		return nil, err
	}
	found, err := w.store.Check(id, schema)
	if err != nil {
		return nil, fmt.Errorf("check the workflow: %w", err)
	}
	var refused, warnings []string
	for _, p := range found {
		if p.Error {
			refused = append(refused, p.text())
		} else {
			warnings = append(warnings, p.text())
		}
	}
	if len(refused) > 0 {
		return notSaved(refused), nil
	}
	if err := w.store.Save(id, schema, fmt.Sprintf("Written by the agent of %s in run %s", w.schemaID, w.runID)); err != nil {
		return nil, fmt.Errorf("save the workflow: %w", err)
	}
	result := map[string]any{"saved": true, "name": doc.Name, "workflowId": id}
	if before != nil && before.Trigger != nil {
		result["turnedOff"] = "it does not start by itself anymore: the approval was for the version before, so ask again"
	}
	if len(warnings) > 0 {
		result["warnings"] = toList(warnings)
	}
	return result, nil
}

func (p WorkflowProblem) text() string { return strings.TrimPrefix(p.Path+": "+p.Message, ": ") }

func notSaved(problems []string) map[string]any {
	return map[string]any{"saved": false, "problems": toList(problems)}
}

func toList(texts []string) []any {
	out := make([]any, len(texts))
	for i, text := range texts {
		out[i] = text
	}
	return out
}

// mayWrite refuses to replace a workflow that a person changed, and one more than an owner may have.
// It returns the version saved before, or nil.
func (w *workflowWriter) mayWrite(id string) (*storedSchema, error) {
	stored, err := w.store.Find(id)
	if err != nil {
		return nil, fmt.Errorf("read the workflow: %w", err)
	}
	if stored != nil {
		return readStored(stored)
	}
	own, err := w.store.List(w.prefix)
	if err != nil {
		return nil, fmt.Errorf("list the workflows: %w", err)
	}
	if len(own) >= maxOwnWorkflows {
		return nil, fmt.Errorf("you already have %d workflows, the most you can have: change or delete one", len(own))
	}
	return nil, nil
}

func (w *workflowWriter) list(map[string]any) (map[string]any, error) {
	own, err := w.store.List(w.prefix)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(own))
	for _, stored := range own {
		items = append(items, map[string]any{"name": strings.TrimPrefix(stored.ID, w.prefix), "workflowId": stored.ID, "title": stored.Name})
	}
	return map[string]any{"workflows": items}, nil
}

// find returns a workflow of this owner as the model wrote it.
func (w *workflowWriter) find(args map[string]any) (id string, doc *workflowDoc, err error) {
	name, _ := args["name"].(string)
	if !workflowName.MatchString(name) {
		return "", nil, errWorkflowName
	}
	id = w.prefix + name
	stored, err := w.store.Find(id)
	if err != nil {
		return "", nil, fmt.Errorf("read the workflow: %w", err)
	}
	if stored == nil {
		return "", nil, fmt.Errorf("you have no workflow named %q", name)
	}
	doc, err = decodeStored(stored)
	if err != nil {
		return "", nil, err
	}
	doc.Name = name
	doc.hideBindings(w.steps)
	return id, doc, nil
}

func (w *workflowWriter) read(args map[string]any) (map[string]any, error) {
	id, doc, err := w.find(args)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"name": doc.Name, "description": doc.Description, "nodes": doc.Nodes, "edges": doc.Edges}
	stored, err := w.readStored(id)
	if err != nil {
		return nil, err
	}
	switch trigger := stored.Trigger; {
	case trigger == nil:
	case trigger.Cron != nil:
		result["startsOn"] = map[string]any{"schedule": trigger.Cron}
	case trigger.Webhook != nil:
		result["startsOn"] = map[string]any{"webhook": "POST " + webhookPrefix + trigger.Webhook.Path}
	}
	return result, nil
}

func (w *workflowWriter) remove(args map[string]any) (map[string]any, error) {
	id, _, err := w.find(args)
	if err != nil {
		return nil, err
	}
	if err := w.store.Delete(id); err != nil {
		return nil, fmt.Errorf("delete the workflow: %w", err)
	}
	return map[string]any{"deleted": true}, nil
}

func (w *workflowWriter) listRuns(args map[string]any) (map[string]any, error) {
	name, _ := args["name"].(string)
	if !workflowName.MatchString(name) {
		return nil, errWorkflowName
	}
	runs, err := w.store.Runs(w.prefix+name, w.environment, maxListedRuns)
	if err != nil {
		return nil, fmt.Errorf("list the runs: %w", err)
	}
	items := make([]any, 0, len(runs))
	for _, run := range runs {
		item := map[string]any{"runId": run.ID, "status": run.Status, "startedAt": run.StartedAt.UTC().Format(time.RFC3339)}
		if run.Error != "" {
			item["error"] = run.Error
		}
		items = append(items, item)
	}
	return map[string]any{"runs": items}, nil
}

// ownRun returns a run of one of this owner's workflows.
func (w *workflowWriter) ownRun(runID string) (*WorkflowRunDetails, error) {
	run, err := w.store.Run(runID)
	if err != nil {
		return nil, fmt.Errorf("read the run: %w", err)
	}
	if run == nil || !strings.HasPrefix(run.SchemaID, w.prefix) || run.Environment != w.environment {
		return nil, fmt.Errorf("none of your workflows has a run %q", runID)
	}
	return run, nil
}

func (w *workflowWriter) runDetails(args map[string]any) (map[string]any, error) {
	runID, _ := args["runId"].(string)
	run, err := w.ownRun(runID)
	if err != nil {
		return nil, err
	}
	details := map[string]any{"name": strings.TrimPrefix(run.SchemaID, w.prefix), "status": run.Status, "input": w.show(run.Input)}
	if run.Error != "" {
		details["error"] = w.show(run.Error)
	}
	shown := run.Steps
	if left := len(shown) - maxShownSteps; left > 0 {
		half := maxShownSteps / 2
		shown = slices.Concat(shown[:half], shown[len(shown)-half:])
		details["stepsLeftOut"] = left
	}
	steps := make([]any, 0, len(shown))
	for _, s := range shown {
		step := map[string]any{"node": s.Node, "status": s.Status, "input": w.show(s.Input), "output": w.show(s.Output)}
		if s.Error != "" {
			step["error"] = w.show(s.Error)
		}
		steps = append(steps, step)
	}
	details["steps"] = steps
	return details, nil
}

// show makes a value of a run small enough for the model. Credentials go before the cut, which could
// otherwise leave half of one.
func (w *workflowWriter) show(value any) any {
	var plain any
	b, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(b, &plain)
	}
	if err != nil {
		return "a value that cannot be shown"
	}
	return cutValue(scrubData(plain, w.secrets), maxShownDepth)
}

func cutValue(value any, depth int) any {
	switch v := value.(type) {
	case string:
		return shorten(v, maxShownText)
	case []any:
		if depth == 0 {
			return fmt.Sprintf("a list of %d", len(v))
		}
		out := make([]any, 0, min(len(v), maxShownItems+1))
		for _, item := range v[:min(len(v), maxShownItems)] {
			out = append(out, cutValue(item, depth-1))
		}
		if left := len(v) - maxShownItems; left > 0 {
			out = append(out, fmt.Sprintf("and %d more", left))
		}
		return out
	case map[string]any:
		if depth == 0 {
			return fmt.Sprintf("an object with %d fields", len(v))
		}
		out := make(map[string]any, len(v))
		for i, key := range slices.Sorted(maps.Keys(v)) {
			if i == 2*maxShownItems {
				out["..."] = fmt.Sprintf("and %d more fields", len(v)-i)
				break
			}
			out[key] = cutValue(v[key], depth-1)
		}
		return out
	default:
		return value
	}
}

// prepareRun returns the trigger input and the workflow of a workflow_run call. The workflow is checked
// again, because the node may offer less than when it was saved, or a person changed it.
func (w *workflowWriter) prepareRun(args map[string]any) (input, bound map[string]any, err error) {
	if w.runs >= w.config.maxRuns {
		return nil, nil, fmt.Errorf("you already started %d runs, the most you can start for one task", w.runs)
	}
	id, doc, err := w.find(args)
	if err != nil {
		return nil, nil, err
	}
	if problems := doc.check(w.steps); len(problems) > 0 {
		return nil, nil, fmt.Errorf("this workflow cannot run anymore, save it again without these problems: %s", strings.Join(problems, "; "))
	}
	trigger, _ := args["input"].(map[string]any)
	if source, _ := args["sameInputAs"].(string); source != "" {
		if len(trigger) > 0 {
			return nil, nil, errors.New("give input or sameInputAs, not both")
		}
		run, err := w.ownRun(source)
		if err != nil {
			return nil, nil, err
		}
		if !run.HasInput {
			return nil, nil, fmt.Errorf("the input of run %s is not known", source)
		}
		trigger = run.Input
	}
	w.runs++
	return map[string]any{"input": trigger}, map[string]any{"schemaId": id}, nil
}

// --- The steps a workflow may have ---

// workflowStep is one function a workflow of the agent may use, by the name the model writes.
type workflowStep struct {
	functionID  string
	description string
	parameters  map[string]any // JSON Schema of the inputs the model may fill
	openInputs  bool           // any other input is allowed too
	outputs     map[string]any
	branches    []WorkflowBranch
	bound       map[string]any // inputs the node filled in, credentials as references
	effect      Effect
}

func (s workflowStep) describe(name string) map[string]any {
	d := map[string]any{"function": name, "inputs": s.parameters, "outputs": s.outputs}
	if s.description != "" {
		d["description"] = s.description
	}
	if s.openInputs {
		d["note"] = "It also takes any other input, by the name you give in mapTo."
	}
	if len(s.branches) > 0 {
		branches := make([]any, 0, len(s.branches))
		for _, b := range s.branches {
			branches = append(branches, map[string]any{"name": b.Name, "value": b.Value})
		}
		d["conditionalEdges"] = branches
	}
	return d
}

// workflowSteps returns the functions the agent has as tools and the ones without effect outside. Tools
// of MCP servers and other agents are not functions, so a workflow cannot use them.
func (e *agentExecutor) workflowSteps() map[string]workflowStep {
	steps := make(map[string]workflowStep)
	add := func(name string, d *ToolDescriptor, bound map[string]any) {
		steps[name] = workflowStep{
			functionID: d.FunctionID, description: d.Description, parameters: d.Parameters, openInputs: d.OpenInputs,
			outputs: d.Outputs, branches: d.Branches, bound: bound, effect: d.Effect,
		}
	}
	for _, d := range e.tools.WorkflowSteps() {
		add(d.FunctionID, &d, nil)
	}
	for _, t := range e.offered {
		if t.function == nil {
			continue
		}
		bt, isBound := e.bound[t.name]
		name := t.function.FunctionID
		if isBound {
			name = cmp.Or(bt.name, name)
		}
		add(name, t.function, bt.written)
		if t.savesTo != "" {
			steps[name] = steps[name].withoutFile(t.savesTo)
		}
	}
	return steps
}

// withoutFile takes the input that names a file off a step, unless the function needs it. A workflow has no folder
// of its own, so it gets the content itself.
func (s workflowStep) withoutFile(input string) workflowStep {
	properties, _ := s.parameters["properties"].(map[string]any)
	required, _ := s.parameters["required"].([]string)
	if slices.Contains(required, input) {
		return s
	}
	properties = maps.Clone(properties)
	delete(properties, input)
	s.parameters = toolSchema(properties, required)
	return s
}

// fills reports whether these inputs are the ones the node filled in.
func (s workflowStep) fills(given map[string]any) bool {
	for name, value := range s.bound {
		if got, ok := given[name]; !ok || !reflect.DeepEqual(plainValue(value), plainValue(got)) {
			return false
		}
	}
	return true
}

// plainValue returns a value as it is after it was saved as JSON.
func plainValue(value any) any {
	b, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var out any
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&out); err != nil {
		return value
	}
	return out
}
