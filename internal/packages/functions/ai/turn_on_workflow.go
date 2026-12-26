package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// Turning on a workflow an agent wrote (ADR-0112). The agent asks for a schedule or a webhook, the
// engine tells a person what the workflow does, and only the approval of that person turns it on. The
// author of the node chooses who is asked. The model writes neither the question nor the trigger.

const (
	defaultMinInterval = time.Hour
	minMinInterval     = time.Minute
	// maxTurnOnRequests caps how often one run of an agent asks people.
	maxTurnOnRequests = 5
	// checkedSlots is how many starts of a schedule are looked at to find out how often it starts.
	checkedSlots = 200
	// reservedInput starts the names the engine gives a meaning in the input of a run.
	reservedInput = "fuse"
	// turnOnRequestKey holds the turnOnRequest among the inputs of the approval.
	turnOnRequestKey = "turnOn"

	triggerCron    = "cron"
	triggerWebhook = "webhook"
	webhookPrefix  = "/v1/hooks"

	metadataApproval = "turnedOnByApproval"
)

type (
	// turnOnConfig is the turnOn field of the workflows input.
	turnOnConfig struct {
		approval     map[string]any // inputs of fuse/pkg/approval/request, with references
		minInterval  time.Duration
		webhookToken string // reference; empty when callers use an API key of the engine
	}

	// storedTrigger is the part of a triggerConfig that the engine writes for an agent.
	storedTrigger struct {
		Type    string         `json:"type"`
		Cron    *storedCron    `json:"cron,omitempty"`
		Webhook *storedWebhook `json:"webhook,omitempty"`
	}
	storedCron struct {
		Expression  string         `json:"expression"`
		Timezone    string         `json:"timezone"`
		Input       map[string]any `json:"input,omitempty"`
		Environment string         `json:"environment"`
		Overlap     string         `json:"overlap"`
	}
	storedWebhook struct {
		Path        string            `json:"path"`
		Environment string            `json:"environment"`
		Auth        storedWebhookAuth `json:"auth"`
	}
	storedWebhookAuth struct {
		Type  string `json:"type"`
		Token string `json:"token,omitempty"`
	}

	// turnOnRequest is what a person approves: this trigger, for this version of the workflow.
	turnOnRequest struct {
		SchemaID string        `json:"schemaId"`
		Digest   string        `json:"digest"`
		Trigger  storedTrigger `json:"trigger"`
	}
)

func parseTurnOnConfig(raw any) (*turnOnConfig, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("workflows.turnOn must be an object with approval")
	}
	c := &turnOnConfig{minInterval: defaultMinInterval}
	for name, value := range object {
		switch name {
		case "approval":
			if c.approval, ok = value.(map[string]any); !ok {
				return nil, errors.New("workflows.turnOn.approval must be an object")
			}
		case "minInterval":
			text, _ := value.(string)
			d, err := time.ParseDuration(text)
			if err != nil || d < minMinInterval {
				return nil, fmt.Errorf("workflows.turnOn.minInterval must be a duration of %s or more, such as 15m", minMinInterval)
			}
			c.minInterval = d
		case "webhookToken":
			c.webhookToken, _ = value.(string)
			if !secrets.HasSecretRef(c.webhookToken) && !secrets.HasCredentialRef(c.webhookToken) {
				return nil, errors.New("workflows.turnOn.webhookToken must be a reference such as {{secret:NAME}}")
			}
		default:
			return nil, fmt.Errorf("workflows.turnOn has no field %q; the fields are approval, minInterval and webhookToken", name)
		}
	}
	if c.approval["approvers"] == nil {
		return nil, errors.New("workflows.turnOn.approval.approvers is required: it says who may turn a workflow on")
	}
	for _, name := range []string{"title", "message", "onReject"} {
		if _, given := c.approval[name]; given {
			return nil, fmt.Errorf("workflows.turnOn.approval.%s is written by the engine, leave it out", name)
		}
	}
	return c, nil
}

// addTurnOnTools offers the tools to turn workflows on and off, when the node has turnOn.
func (e *agentExecutor) addTurnOnTools(ctx context.Context) ([]*agentTool, error) {
	w := e.workflows
	c := w.config.turnOn
	if c == nil {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(c.approval))
	if _, err := e.tools.BoundTool(approval.RequestFullFunctionID, names); err != nil {
		return nil, fmt.Errorf("workflows.turnOn.approval: %w", err)
	}
	account, err := e.resolveBinding(ctx, toolBinding{Function: approval.RequestFullFunctionID, Bind: c.approval})
	if err != nil {
		return nil, fmt.Errorf("workflows.turnOn.approval: %w", err)
	}
	for _, call := range e.saved.recorded {
		if call.Tool == toolWorkflowTurnOn {
			w.turnOns++
		}
	}
	return []*agentTool{
		w.turnOnTool(slices.Concat(w.secrets, account.secrets)),
		w.tool(toolWorkflowTurnOff, "Take the schedule or the webhook off a workflow you wrote, so it only runs when you run it.",
			nameParameter, nameRequired, w.turnOff),
	}, nil
}

func (w *workflowWriter) turnOnTool(hidden []string) *agentTool {
	return &agentTool{
		name: toolWorkflowTurnOn, id: toolWorkflowTurnOn,
		description: fmt.Sprintf("Ask a person to let a workflow you wrote start by itself, on a schedule or when a webhook is called, and wait for the answer. "+
			"Run it first and see that it works, because the person approves this version: saving it again turns it off. "+
			"Give schedule or webhook, not both. A schedule starts at most once every %s. "+
			"When the answer is no, do not ask again for the same thing.", w.config.turnOn.minInterval),
		parameters: toolSchema(map[string]any{
			"name":   nameParameter["name"],
			"reason": map[string]any{"type": "string", "description": "Why it should start by itself, for the person who decides"},
			"schedule": map[string]any{
				"type": jsonTypeObject, "required": []string{"expression"},
				"properties": map[string]any{
					"expression": map[string]any{"type": "string", "description": "Cron expression with 5 fields, such as 0 8 * * 1-5"},
					"timezone":   map[string]any{"type": "string", "description": "IANA name, such as America/Sao_Paulo. UTC when missing"},
					"input":      map[string]any{"type": jsonTypeObject, "description": "The input of every run"},
				},
			},
			"webhook": map[string]any{"type": "boolean", "description": "true to start it with an HTTP POST, whose JSON body is the input of the run"},
		}, []string{"name", "reason"}),
		slow: &slowCall{
			functionID: system.TurnOnWorkflowFullFunctionID, restartable: true, secrets: hidden, prepare: w.prepareTurnOn,
		},
		call: func(context.Context, string, map[string]any) toolOutcome { return toolOutcome{err: toolCrashed} }, // the engine runs it
	}
}

// prepareTurnOn returns the inputs of the approval. The question is about the workflow as it is saved now.
func (w *workflowWriter) prepareTurnOn(args map[string]any) (input, bound map[string]any, err error) {
	if w.turnOns >= maxTurnOnRequests {
		return nil, nil, fmt.Errorf("you already asked %d times, the most you can ask for one task", w.turnOns)
	}
	id, doc, err := w.find(args)
	if err != nil {
		return nil, nil, err
	}
	if problems := doc.check(w.steps); len(problems) > 0 {
		return nil, nil, fmt.Errorf("save the workflow again without these problems first: %s", strings.Join(problems, "; "))
	}
	reason, _ := args["reason"].(string)
	if strings.TrimSpace(reason) == "" || utf8.RuneCountInString(reason) > maxWorkflowDescription {
		return nil, nil, fmt.Errorf("reason must have 1 to %d characters", maxWorkflowDescription)
	}
	now := time.Now()
	trigger, starts, err := w.triggerFrom(id, args, now)
	if err != nil {
		return nil, nil, err
	}
	stored, err := w.readStored(id)
	if err != nil {
		return nil, nil, err
	}
	request := turnOnRequest{SchemaID: id, Digest: stored.digest(), Trigger: *trigger}
	problems, err := checkTurnedOn(w.store, stored, request, "")
	if err != nil {
		return nil, nil, err
	}
	if problems != "" {
		return nil, nil, fmt.Errorf("the workflow cannot start by itself: %s", problems)
	}
	language, _ := w.config.turnOn.approval["language"].(string)
	question := turnOnQuestion{agent: w.schemaID, doc: doc, steps: w.steps, trigger: trigger, starts: starts, reason: reason}
	title, message, err := question.write(language)
	if err != nil {
		return nil, nil, err
	}
	w.turnOns++
	return map[string]any{"title": title, "message": message, turnOnRequestKey: request}, w.config.turnOn.approval, nil
}

func (w *workflowWriter) readStored(id string) (*storedSchema, error) {
	schema, err := w.store.Find(id)
	if err != nil {
		return nil, fmt.Errorf("read the workflow: %w", err)
	}
	return readStored(schema)
}

// triggerFrom builds the trigger. The address of a webhook and who may call it are not the model's choice.
func (w *workflowWriter) triggerFrom(id string, args map[string]any, now time.Time) (*storedTrigger, []time.Time, error) {
	schedule, _ := args["schedule"].(map[string]any)
	webhook, _ := args["webhook"].(bool)
	if (schedule != nil) == webhook {
		return nil, nil, errors.New("give either schedule or webhook")
	}
	if webhook {
		access := storedWebhookAuth{Type: "apiKey"}
		if token := w.config.turnOn.webhookToken; token != "" {
			access = storedWebhookAuth{Type: "bearer", Token: token}
		}
		return &storedTrigger{Type: triggerWebhook, Webhook: &storedWebhook{Path: "/" + id, Environment: w.environment, Auth: access}}, nil, nil
	}
	return w.scheduleFrom(schedule, now)
}

func (w *workflowWriter) scheduleFrom(args map[string]any, now time.Time) (*storedTrigger, []time.Time, error) {
	var asked struct {
		Expression string         `json:"expression"`
		Timezone   string         `json:"timezone"`
		Input      map[string]any `json:"input"`
	}
	data, err := json.Marshal(args)
	if err == nil {
		err = decodeStrict(data, &asked)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("schedule: %w; it has expression, timezone and input", err)
	}
	if hasReference(plainValue(args)) {
		return nil, nil, errors.New("schedule: {{secret:...}} and {{credential:...}} are not allowed")
	}
	for name := range asked.Input {
		if strings.HasPrefix(name, reservedInput) {
			return nil, nil, fmt.Errorf("schedule.input: names that start with %q are reserved", reservedInput)
		}
	}
	if asked.Timezone == "" {
		asked.Timezone = "UTC"
	}
	location, err := time.LoadLocation(asked.Timezone)
	if err != nil || location == time.Local {
		return nil, nil, fmt.Errorf("schedule.timezone %q is not an IANA name, such as America/Sao_Paulo", asked.Timezone)
	}
	starts, err := scheduleStarts(asked.Expression, location, w.config.turnOn.minInterval, now)
	if err != nil {
		return nil, nil, err
	}
	return &storedTrigger{Type: triggerCron, Cron: &storedCron{
		Expression: asked.Expression, Timezone: asked.Timezone, Input: asked.Input, Environment: w.environment, Overlap: "skip",
	}}, starts, nil
}

// scheduleStarts returns the next starts of a schedule. It refuses one that starts too often.
func scheduleStarts(expression string, location *time.Location, minInterval time.Duration, now time.Time) ([]time.Time, error) {
	if strings.Contains(expression, "=") {
		return nil, errors.New("schedule.expression: the timezone goes in timezone")
	}
	parsed, err := cron.ParseStandard("CRON_TZ=" + location.String() + " " + expression)
	if err != nil {
		return nil, fmt.Errorf("schedule.expression: %w", err)
	}
	var starts []time.Time
	for at := now.In(location); len(starts) < checkedSlots; {
		next := parsed.Next(at)
		if next.IsZero() {
			break
		}
		if len(starts) > 0 && next.Sub(at) < minInterval {
			return nil, fmt.Errorf("schedule.expression starts the workflow more than once in %s, which is not allowed here", minInterval)
		}
		starts, at = append(starts, next), next
	}
	if len(starts) == 0 {
		return nil, errors.New("schedule.expression never starts the workflow")
	}
	return starts, nil
}

// turnOff saves the workflow without its trigger. It needs no approval.
func (w *workflowWriter) turnOff(args map[string]any) (map[string]any, error) {
	id, _, err := w.find(args)
	if err != nil {
		return nil, err
	}
	stored, err := w.readStored(id)
	if err != nil {
		return nil, err
	}
	if stored.Trigger == nil {
		return map[string]any{"turnedOff": true, "note": "it was not on"}, nil
	}
	stored.Trigger, stored.OnFailure = nil, &storedNotices{Notify: []any{}}
	delete(stored.Metadata, metadataApproval)
	schema, err := stored.sign()
	if err != nil {
		return nil, err
	}
	if err := w.store.Save(id, schema, fmt.Sprintf("Turned off by the agent of %s in run %s", w.schemaID, w.runID)); err != nil {
		return nil, fmt.Errorf("turn the workflow off: %w", err)
	}
	return map[string]any{"turnedOff": true}, nil
}

// turnedOn returns the schema with the trigger. Its runs have nobody watching, so the failure notices
// of the engine are on again.
func (s storedSchema) turnedOn(request turnOnRequest, approvalID string) ([]byte, error) {
	s.Trigger, s.OnFailure, s.Metadata = &request.Trigger, nil, maps.Clone(s.Metadata)
	s.Metadata[metadataApproval] = approvalID
	return s.sign()
}

// checkTurnedOn returns why the engine would refuse the workflow with its trigger.
func checkTurnedOn(store WorkflowStore, stored *storedSchema, request turnOnRequest, approvalID string) (string, error) {
	schema, err := stored.turnedOn(request, approvalID)
	if err != nil {
		return "", err
	}
	found, err := store.Check(request.SchemaID, schema)
	if err != nil {
		return "", fmt.Errorf("check the workflow: %w", err)
	}
	var refused []string
	for _, p := range found {
		if p.Error || strings.HasPrefix(p.Path, "triggerConfig") {
			refused = append(refused, p.text())
		}
	}
	return strings.Join(refused, "; "), nil
}

// TurnOnWorkflow carries out the answer to a workflow_turn_on call and returns what the agent reads.
// Only the engine calls it, with the approval it stored itself. It may run again after a restart. An
// error means that the store failed and the call should be tried again.
func TurnOnWorkflow(store WorkflowStore, input []byte, answer *approval.Approval) (map[string]any, error) {
	result := map[string]any{"turnedOn": false, "decision": string(answer.Status)}
	if answer.Comment != "" {
		result["comment"] = answer.Comment
	}
	if answer.Status != approval.StatusApproved {
		return result, nil
	}
	not := func(reason string) (map[string]any, error) {
		result["reason"] = reason
		return result, nil
	}
	var asked map[string]json.RawMessage
	var request turnOnRequest
	if err := json.Unmarshal(input, &asked); err != nil {
		return not("the request cannot be read")
	}
	if err := decodeStrict(asked[turnOnRequestKey], &request); err != nil {
		return not("the request cannot be read")
	}
	schema, err := store.Find(request.SchemaID)
	if err != nil {
		return nil, fmt.Errorf("read the workflow: %w", err)
	}
	if schema == nil {
		return not("the workflow was deleted before the approval")
	}
	stored, err := readStored(schema)
	if err != nil {
		return not(err.Error())
	}
	if stored.Metadata[metadataApproval] != answer.ID {
		if stored.digest() != request.Digest {
			return not("the workflow changed after the question, so the approval is not for this version: ask again")
		}
		problems, err := checkTurnedOn(store, stored, request, answer.ID)
		if err != nil {
			return nil, err
		}
		if problems != "" {
			return not(problems)
		}
		on, err := stored.turnedOn(request, answer.ID)
		if err != nil {
			return nil, err
		}
		if err := store.Save(request.SchemaID, on, "Turned on by the approval "+answer.ID); err != nil {
			return nil, fmt.Errorf("turn the workflow on: %w", err)
		}
	}
	result["turnedOn"] = true
	if hook := request.Trigger.Webhook; hook != nil {
		result["webhook"] = "POST " + webhookPrefix + hook.Path
	}
	return result, nil
}
