package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/open-source-cloud/fuse/internal/events"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/internal/typeschema"
	"github.com/open-source-cloud/fuse/pkg/strutil"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/robfig/cron/v3"
)

// This file has the checks for what a save accepts and a run then gets wrong, most often with only
// a log line. They use the engine's own functions where they can, so they answer what a run does.

const forEachEdgeName = "each"

// checkReachability warns about nodes no path from the trigger reaches.
func (c *schemaChecker) checkReachability() {
	trigger := c.triggerID()
	if trigger == "" || len(c.edges) == 0 {
		return
	}
	reached := c.walk(trigger, checkedEdge.forward)
	for i, node := range c.schema.Nodes {
		if node != nil && node.ID != "" && node.ID != trigger && !reached[node.ID] {
			c.warn(ProblemUnreachableNode, fmt.Sprintf("nodes[%d]", i), "no path from the trigger node %q reaches this node, so it never runs", trigger)
		}
	}
}

// checkMappings checks the inputs each edge gives to its node.
func (c *schemaChecker) checkMappings() {
	for _, edge := range c.edges {
		for i, mapping := range edge.Input {
			c.checkMapping(edge, mapping, fmt.Sprintf("%s.input[%d]", edge.path, i))
		}
	}
}

func (c *schemaChecker) checkMapping(edge checkedEdge, mapping InputMapping, path string) {
	if c.reported[path] {
		return // refused already
	}
	if mapping.MapTo == "" {
		c.warn(ProblemInvalidMapping, path+".mapTo", "is missing, so the value is dropped")
		return
	}
	target := c.functions[edge.To]
	if target == nil {
		return
	}
	param, declared := target.Input.Parameters[mapping.MapTo]
	if !declared && !target.Input.CustomParameters {
		c.warn(ProblemUnknownInput, path+".mapTo", "function %q has no input %q, so the value is dropped; its inputs are %s",
			c.nodes[edge.To].Function, mapping.MapTo, parameterNames(target.Input.Parameters))
		return
	}

	switch mapping.Source {
	case SourceSchema:
		if err := ValidateInputMapping(&param, mapping.Value); err != nil {
			c.warn(ProblemInputTypeMismatch, path+".value", "the node fails when it runs: %s", err)
		}
	case SourceFlow:
		c.checkFlowMapping(edge, mapping, param, path+".variable")
	case SourceSecret:
		if mapping.Variable == "" {
			c.warn(ProblemInvalidMapping, path+".variable", "must name the secret; the value is dropped")
		}
	case SourceCredential:
		if dot := strings.LastIndex(mapping.Variable, "."); dot <= 0 || dot == len(mapping.Variable)-1 {
			c.warn(ProblemInvalidMapping, path+".variable", "must be \"<credential id>.<field>\"; the value is dropped")
		}
	default:
		c.warn(ProblemInvalidMapping, path+".source", "must be one of schema, flow, secret, credential, not %q; the value is dropped", string(mapping.Source))
	}
}

// checkFlowMapping checks a value read from the output of an earlier node.
func (c *schemaChecker) checkFlowMapping(edge checkedEdge, mapping InputMapping, param pkgworkflow.ParameterSchema, path string) {
	nodeID, _, hasField := strings.Cut(mapping.Variable, ".")
	source := c.nodes[nodeID]
	if source == nil {
		c.warn(ProblemInvalidMapping, path, "%q must be \"<node id>.<output>\" with the id of an earlier node; the input gets no value", mapping.Variable)
		return
	}
	if !c.mayRunBefore(edge.To)[nodeID] {
		c.warn(ProblemOutputNotReady, path, "node %q does not run before %q, so the input gets no value", nodeID, edge.To)
		return
	}
	if !hasField {
		c.checkWholeOutput(edge, mapping, param, path)
		return
	}
	metadata := c.functions[nodeID]
	if metadata == nil || nodeID == c.triggerID() {
		return // the payload of the trigger is not described anywhere
	}
	field := strutil.AfterFirstDot(mapping.Variable)
	output, declared := metadata.Output.Parameters[field]
	if !declared {
		if !c.functions[edge.To].Input.CustomParameters {
			c.warn(ProblemUnknownOutput, path, "function %q has no output %q, so the value is dropped; its outputs are %s",
				source.Function, field, parameterNames(metadata.Output.Parameters))
		}
		return
	}
	if param.Type == "" || c.isLoopValue(edge, nodeID) {
		return // passed on as it is
	}
	switch fits, all := countConversions(output.Type, param.Type); {
	case fits == 0:
		c.warn(ProblemInputTypeMismatch, path, "output %q is %s and input %q is %s, so the node fails when it runs", mapping.Variable, output.Type, mapping.MapTo, param.Type)
	case fits < all && output.Type == typeString && isNumberOrBool(param.Type):
		c.warn(ProblemInputTypeMismatch, path, "output %q is string and input %q is %s: the node fails when the text is not a valid %s", mapping.Variable, mapping.MapTo, param.Type, strings.TrimPrefix(param.Type, "[]"))
	}
}

// checkWholeOutput checks a variable that is only a node id, which reads all of its output as an
// object. A run looks it up as an output of the node the edge leaves, so it only works from the
// trigger node or into a function with custom inputs.
func (c *schemaChecker) checkWholeOutput(edge checkedEdge, mapping InputMapping, param pkgworkflow.ParameterSchema, path string) {
	if edge.From != c.triggerID() && !c.functions[edge.To].Input.CustomParameters {
		c.warn(ProblemUnknownOutput, path, "%q names a node and no output, so the value is dropped; use \"%s.<output>\"", mapping.Variable, mapping.Variable)
		return
	}
	if fits, _ := countConversions(typeMap, param.Type); param.Type != "" && fits == 0 {
		c.warn(ProblemInputTypeMismatch, path, "%q is an object and input %q is %s, so the node fails when it runs", mapping.Variable, mapping.MapTo, param.Type)
	}
}

// isLoopValue reports whether an edge that enters a loop reads a value of the loop, which the
// engine passes on without a conversion.
func (c *schemaChecker) isLoopValue(edge checkedEdge, sourceID string) bool {
	return edge.From == sourceID && c.isForEach(sourceID) && edge.entersLoop()
}

// Types that a function declares for its inputs and outputs.
const (
	typeString = "string"
	typeInt    = "int"
	typeNumber = "float64"
	typeBool   = "bool"
	typeMap    = "map"
	typeList   = "array"
)

// typeSamples are values an output of each type may have.
var typeSamples = map[string][]any{
	typeString: {"text", "1", "true", "{}"},
	typeInt:    {1},
	typeNumber: {1.0},
	typeBool:   {true},
	typeMap:    {map[string]any{}},
	typeList:   {[]any{}},
}

// countConversions tries the conversions a run makes from an output to an input, and returns how
// many of the sample values pass.
func countConversions(outputType, inputType string) (fits, all int) {
	for _, value := range samplesOf(outputType) {
		all++
		converted, err := typeschema.ParseValue(inputType, value)
		if err == nil && ValidateInputMapping(&pkgworkflow.ParameterSchema{Type: inputType}, converted) == nil {
			fits++
		}
	}
	return fits, all
}

func samplesOf(outputType string) []any {
	switch outputType {
	case typeString, typeInt, typeNumber, typeBool, typeMap, typeList:
		return typeSamples[outputType]
	case "integer":
		return typeSamples[typeInt]
	case "float", "number":
		return typeSamples[typeNumber]
	case "boolean":
		return typeSamples[typeBool]
	case "object", "map[string]any", "map[string]string":
		return typeSamples[typeMap]
	}
	if strings.HasPrefix(outputType, "[]") {
		return typeSamples[typeList]
	}
	var every []any // any, or a type the engine does not know
	for _, samples := range typeSamples {
		every = append(every, samples...)
	}
	return every
}

func isNumberOrBool(inputType string) bool {
	switch strings.TrimPrefix(inputType, "[]") {
	case typeInt, "integer", "float", typeNumber, "number", typeBool, "boolean":
		return true
	}
	return false
}

// checkRequiredInputs warns about required inputs that no edge gives a value to. The trigger node is
// left out, because its input comes with each run.
func (c *schemaChecker) checkRequiredInputs() {
	trigger := c.triggerID()
	for i, node := range c.schema.Nodes {
		if node == nil || node.ID == trigger || c.functions[node.ID] == nil || c.nodes[node.ID] != node {
			continue
		}
		if node.Merge != nil && node.Merge.Strategy == MergeKeyed {
			continue // the inputs arrive grouped by edge
		}
		given, entered := c.givenInputs(node.ID)
		if !entered {
			continue
		}
		for _, name := range missingInputs(c.functions[node.ID], given) {
			c.warn(ProblemMissingInput, fmt.Sprintf("nodes[%d]", i), "function %q requires the input %q, and no edge into the node maps it", node.Function, name)
		}
	}
}

// missingInputs returns the inputs a function requires that are not given and have no default.
func missingInputs(function *packages.FunctionMetadata, given map[string]bool) []string {
	var missing []string
	for _, name := range sortedKeys(function.Input.Parameters) {
		if parameter := function.Input.Parameters[name]; parameter.Required && !given[name] && isEmptyDefault(parameter.Default) {
			missing = append(missing, name)
		}
	}
	return missing
}

// givenInputs returns the inputs the edges into a node map, and whether there is such an edge.
func (c *schemaChecker) givenInputs(nodeID string) (given map[string]bool, entered bool) {
	given = map[string]bool{}
	for _, edge := range c.edges {
		if edge.To != nodeID {
			continue
		}
		entered = true
		for _, mapping := range edge.Input {
			given[mapping.MapTo] = true
		}
		if c.isForEach(edge.From) && edge.entersLoop() {
			for _, name := range []string{"item", "batch", "index", "total", "isLast"} {
				given[name] = true // every iteration has these
			}
		}
	}
	return given, entered
}

func isEmptyDefault(value any) bool {
	if value == nil {
		return true
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.String, reflect.Slice, reflect.Map:
		return rv.Len() == 0
	default:
		return false
	}
}

// checkConditions checks the conditions of the edges.
func (c *schemaChecker) checkConditions() {
	for _, edge := range c.edges {
		source := c.functions[edge.From]
		if edge.Conditional == nil || source == nil {
			continue
		}
		path := edge.path + ".conditional"
		switch {
		case edge.OnError:
			c.warn(ProblemConditionIgnored, path, "an onError edge is followed on every failure, so its condition is ignored")
		case !source.Output.ConditionalOutput:
			c.warn(ProblemConditionIgnored, path, "function %q does not choose between edges, so the condition is ignored and the edge is always followed; use a fuse/pkg/logic/if node",
				c.nodes[edge.From].Function)
		default:
			c.checkCondition(edge, source, path)
		}
	}
}

// checkWaits warns about the key and the filter of a wait that fail its step.
func (c *schemaChecker) checkWaits() {
	for _, edge := range c.edges {
		function := c.nodes[edge.To].Function
		for i, mapping := range edge.Input {
			if mapping.Source != SourceSchema {
				continue
			}
			var err error
			switch {
			case mapping.MapTo == "key" && (function == system.WaitFullFunctionID || function == system.ResumeFullFunctionID):
				_, err = WaitKey(mapping.Value)
			case mapping.MapTo == "filter" && function == system.WaitFullFunctionID:
				filter, _ := mapping.Value.(string)
				err = CheckWaitFilter(filter)
			}
			if err != nil {
				c.warn(ProblemInvalidWait, fmt.Sprintf("%s.input[%d].value", edge.path, i), "the step fails: %s", err)
			}
		}
	}
}

func (c *schemaChecker) checkCondition(edge checkedEdge, source *packages.FunctionMetadata, path string) {
	switch edge.Conditional.Type {
	case ConditionDefault:
	case ConditionExpression:
		if err := c.compileCondition(edge); err != nil {
			c.warn(ProblemInvalidCondition, path+".expression", "the expression fails, so the edge is never followed: %s", err)
		}
	case ConditionExact, "":
		c.checkExactCondition(edge, source, path)
	default:
		c.warn(ProblemInvalidCondition, path+".type", "must be one of exact, expression, default; %q is treated as exact", string(edge.Conditional.Type))
	}
}

// compileCondition compiles an expression with the names it can use in a run.
func (c *schemaChecker) compileCondition(edge checkedEdge) error {
	env := map[string]any{"output": map[string]any{}, edge.From: map[string]any{}}
	for nodeID := range c.mayRunBefore(edge.From) {
		env[nodeID] = map[string]any{}
	}
	_, err := expr.Compile(edge.Conditional.Expression, expr.Env(env), expr.AsBool())
	return err
}

func (c *schemaChecker) checkExactCondition(edge checkedEdge, source *packages.FunctionMetadata, path string) {
	value, function := edge.Conditional.Value, c.nodes[edge.From].Function
	if source.Output.ConditionalOutputField == "" {
		c.warn(ProblemInvalidCondition, path, "function %q has no single value to compare, so the edge is never followed; use type \"expression\"", function)
		return
	}
	if value != nil && !reflect.TypeOf(value).Comparable() {
		c.warn(ProblemInvalidCondition, path+".value", "a list or an object cannot be compared; use type \"expression\"")
		return
	}
	if len(source.Output.Edges) == 0 {
		if value == nil {
			c.warn(ProblemInvalidCondition, path+".value", "is missing, so the edge is never followed; it is compared with the output %q", source.Output.ConditionalOutputField)
		}
		return
	}
	options := make([]string, 0, len(source.Output.Edges))
	for _, option := range source.Output.Edges {
		if reflect.DeepEqual(option.ConditionalEdge.Value, value) {
			return
		}
		options = append(options, fmt.Sprintf("%#v", option.ConditionalEdge.Value))
	}
	slices.Sort(options)
	c.warn(ProblemInvalidCondition, path+".value", "function %q never returns %#v, so the edge is never followed; it returns %s", function, value, strings.Join(options, ", "))
}

// checkLoops checks what the engine needs from the body of a foreach.
func (c *schemaChecker) checkLoops() {
	for i, node := range c.schema.Nodes {
		if node == nil || !c.isForEach(node.ID) {
			continue
		}
		at := slices.IndexFunc(c.edges, func(e checkedEdge) bool { return e.From == node.ID && e.entersLoop() })
		if at < 0 {
			c.warn(ProblemInvalidLoop, fmt.Sprintf("nodes[%d]", i), "needs an edge whose condition is named %q; without it the loop never ends", forEachEdgeName)
			continue
		}
		each := c.edges[at]
		if c.nodes[each.To].Function == system.WaitFullFunctionID {
			c.warn(ProblemInvalidLoop, each.path+".to", "%s cannot be the first node of a loop; put another node before it", system.WaitFullFunctionID)
		}
		c.checkLoopForks(node.ID, each)
	}
}

// checkLoopForks warns about a node in a loop that always starts parallel branches, where the run fails:
// an iteration has one thread.
func (c *schemaChecker) checkLoopForks(loopID string, each checkedEdge) {
	body := c.walk(each.To, func(e checkedEdge) (string, string) {
		if e.From == loopID {
			return "", ""
		}
		return e.forward()
	})
	body[each.To] = true
	delete(body, loopID)
	for i, node := range c.schema.Nodes {
		if node == nil || !body[node.ID] || c.functions[node.ID] == nil {
			continue
		}
		conditional := c.functions[node.ID].Output.ConditionalOutput
		always := map[string]bool{}
		for _, edge := range c.edges {
			if edge.From == node.ID && !edge.OnError && (edge.Conditional == nil || !conditional) {
				always[edge.To] = true
			}
		}
		if len(always) > 1 {
			c.warn(ProblemInvalidLoop, fmt.Sprintf("nodes[%d]", i), "the run fails here: it starts %d branches inside the loop %q, which can only follow one; put them in a workflow of their own and run it with %s", len(always), loopID, system.SubWorkflowFullFunctionID)
		}
	}
}

// checkTrigger checks that the engine can start the workflow the way triggerConfig says.
func (c *schemaChecker) checkTrigger() {
	trigger := c.schema.TriggerConfig
	if trigger == nil {
		return
	}
	missing := false
	switch trigger.Type {
	case TriggerCron:
		if missing = trigger.Cron == nil; !missing && !c.reported["triggerConfig.cron.expression"] {
			if _, err := cron.ParseStandard(trigger.Cron.Spec()); err != nil {
				c.warn(ProblemInvalidTrigger, "triggerConfig.cron", "the schedule is not valid, so the workflow never starts: %s", err)
			}
		}
	case TriggerWebhook:
		if missing = trigger.Webhook == nil; !missing && !strings.HasPrefix(trigger.Webhook.Path, "/") {
			c.warn(ProblemInvalidTrigger, "triggerConfig.webhook.path", "must start with \"/\"; no request reaches %q", trigger.Webhook.Path)
		}
	case TriggerEvent:
		if missing = trigger.Event == nil; !missing {
			c.checkEventTrigger(trigger.Event)
		}
	case TriggerQueue:
		if missing = trigger.Queue == nil; !missing {
			c.checkQueueTrigger(trigger.Queue)
		}
	case TriggerEmail:
		missing = trigger.Email == nil
	}
	if missing {
		c.warn(ProblemInvalidTrigger, "triggerConfig."+string(trigger.Type), "is missing, so the trigger %q never starts the workflow", string(trigger.Type))
	}
}

// runEndEvents are the events that start a workflow.
var runEndEvents = []string{events.EventWorkflowCompleted, events.EventWorkflowFailed, events.EventWorkflowCancelled, events.EventWorkflowEnded}

func (c *schemaChecker) checkEventTrigger(event *EventConfig) {
	if event.EventType != "" && !slices.Contains(runEndEvents, event.EventType) {
		c.warn(ProblemInvalidTrigger, "triggerConfig.event.eventType", "the engine has no event %q, so nothing starts the workflow; use one of %s", event.EventType, strings.Join(runEndEvents, ", "))
	}
	if slices.Contains(event.Workflows, c.schema.ID) {
		c.warn(ProblemInvalidTrigger, "triggerConfig.event.workflows", "names this workflow, and the end of a workflow never starts the same one")
	}
	if event.Filter == "" {
		return
	}
	if _, err := expr.Compile(event.Filter, expr.AllowUndefinedVariables(), expr.AsBool()); err != nil {
		c.warn(ProblemInvalidTrigger, "triggerConfig.event.filter", "the filter fails, so no event starts the workflow: %s", err)
	}
}

func (c *schemaChecker) checkQueueTrigger(queue *QueueConfig) {
	needs := func(field, value string) {
		if value == "" {
			c.warn(ProblemInvalidTrigger, "triggerConfig.queue."+field, "is required by the driver %q; without it the workflow never starts", queue.Driver)
		}
	}
	switch queue.Driver {
	case "sqs", "servicebus":
		needs("queue", queue.Queue)
	case "pubsub":
		needs("project", queue.Project)
		needs("subscription", queue.Subscription)
	}
}

// checkSubWorkflows warns about workflows a node starts that are not saved: the run waits for a
// sub-workflow forever, and an agent gets no answer from another one.
func (c *schemaChecker) checkSubWorkflows() error {
	if c.lookups.SchemaExists == nil {
		return nil
	}
	if err := c.checkFollowedWorkflows(); err != nil {
		return err
	}
	for _, edge := range slices.Concat(c.edges, c.undos) {
		for i, mapping := range edge.Input {
			for _, schemaID := range startedSchemas(c.nodes[edge.To].Function, mapping) {
				if schemaID == c.schema.ID {
					continue
				}
				exists, err := c.lookups.SchemaExists(schemaID)
				if err != nil {
					return fmt.Errorf("look up schema %q: %w", schemaID, err)
				}
				if !exists {
					c.warn(ProblemUnknownSchema, fmt.Sprintf("%s.input[%d].value", edge.path, i), "workflow schema %q is not saved; save it before this workflow runs", schemaID)
				}
			}
		}
	}
	return nil
}

// checkFollowedWorkflows warns about workflows that an event trigger follows and that are not saved.
func (c *schemaChecker) checkFollowedWorkflows() error {
	trigger := c.schema.TriggerConfig
	if trigger == nil || trigger.Type != TriggerEvent || trigger.Event == nil {
		return nil
	}
	for i, schemaID := range trigger.Event.Workflows {
		if schemaID == c.schema.ID {
			continue
		}
		exists, err := c.lookups.SchemaExists(schemaID)
		if err != nil {
			return fmt.Errorf("look up schema %q: %w", schemaID, err)
		}
		if !exists {
			c.warn(ProblemUnknownSchema, fmt.Sprintf("triggerConfig.event.workflows[%d]", i), "workflow schema %q is not saved, so its end never starts this one", schemaID)
		}
	}
	return nil
}

// startedSchemas returns the ids of the workflows that an input written in the schema names.
func startedSchemas(function string, mapping InputMapping) []string {
	if mapping.Source != SourceSchema {
		return nil
	}
	var ids []string
	switch {
	case function == system.SubWorkflowFullFunctionID && mapping.MapTo == "schemaId":
		if id, ok := mapping.Value.(string); ok {
			ids = append(ids, id)
		}
	case function == agentFunctionID && mapping.MapTo == "agents":
		list, _ := mapping.Value.([]any)
		for _, item := range list {
			entry, _ := item.(map[string]any)
			if id, ok := entry["schemaId"].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// Starts reports whether a step of the schema, or the undo of one, names another workflow to start, as a
// sub-workflow or as an agent to ask. A name that is only known when the step runs is not seen.
func (f *GraphSchema) Starts(schemaID string) bool {
	named := func(function string, input []InputMapping) bool {
		return slices.ContainsFunc(input, func(mapping InputMapping) bool {
			return slices.Contains(startedSchemas(function, mapping), schemaID)
		})
	}
	functions := make(map[string]string, len(f.Nodes))
	for _, node := range f.Nodes {
		functions[node.ID] = node.Function
		if node.Undo != nil && named(node.Undo.Function, node.Undo.Input) {
			return true
		}
	}
	return slices.ContainsFunc(f.Edges, func(edge *EdgeSchema) bool {
		return named(functions[edge.To], edge.Input)
	})
}

func (c *schemaChecker) triggerID() string {
	if len(c.schema.Nodes) == 0 || c.schema.Nodes[0] == nil {
		return ""
	}
	return c.schema.Nodes[0].ID
}

func (c *schemaChecker) isForEach(nodeID string) bool {
	node := c.nodes[nodeID]
	return node != nil && node.Function == system.ForEachFullFunctionID
}

// entersLoop reports whether an edge that leaves a foreach node goes to the body of the loop.
func (e checkedEdge) entersLoop() bool {
	return e.Conditional != nil && e.Conditional.Name == forEachEdgeName
}

func (e checkedEdge) forward() (from, to string)  { return e.From, e.To }
func (e checkedEdge) backward() (from, to string) { return e.To, e.From }

// walk returns the nodes reached from start by one step or more.
func (c *schemaChecker) walk(start string, direction func(checkedEdge) (from, to string)) map[string]bool {
	next := make(map[string][]string, len(c.edges))
	for _, edge := range c.edges {
		from, to := direction(edge)
		next[from] = append(next[from], to)
	}
	reached := map[string]bool{}
	pending := []string{start}
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, to := range next[node] {
			if !reached[to] {
				reached[to] = true
				pending = append(pending, to)
			}
		}
	}
	return reached
}

// mayRunBefore returns the nodes that can have an output when a node starts: the ones on a path to
// it, and the bodies of the loops on that path, which end before the loop's "done" edge.
func (c *schemaChecker) mayRunBefore(nodeID string) map[string]bool {
	if before, known := c.before[nodeID]; known {
		return before
	}
	before := c.walk(nodeID, checkedEdge.backward)
	for _, id := range sortedKeys(before) {
		if !c.isForEach(id) {
			continue
		}
		for _, edge := range c.edges {
			if edge.From != id || !edge.entersLoop() {
				continue
			}
			before[edge.To] = true
			for inBody := range c.walk(edge.To, checkedEdge.forward) {
				before[inBody] = true
			}
		}
	}
	c.before[nodeID] = before
	return before
}

func parameterNames(parameters map[string]pkgworkflow.ParameterSchema) string {
	if len(parameters) == 0 {
		return "not declared"
	}
	return strings.Join(sortedKeys(parameters), ", ")
}
