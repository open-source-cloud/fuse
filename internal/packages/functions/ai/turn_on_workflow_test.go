package ai

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const morning = `{"name":"report","reason":"the team reads it at 9","schedule":{"expression":"0 8 * * 1-5","timezone":"America/Sao_Paulo","input":{"sql":"SELECT 1"}}}`

var saveReport = [2]string{toolWorkflowSave, workflowJSON("report", reportNodes, reportEdges)}

// newTurnOnLife is an agent that may ask ana@example.com to turn its workflows on.
func newTurnOnLife(turnOn map[string]any) (*agentLife, *memoryWorkflows) {
	l, store := newWriterLife()
	config := map[string]any{"approval": map[string]any{
		"approvers": []any{"ana@example.com"}, "emailFrom": "fuse@example.com", "emailPassword": "{{secret:TOKEN}}",
	}}
	maps.Copy(config, turnOn)
	l.input["workflows"] = map[string]any{"turnOn": config}
	return l, store
}

// askTurnOn saves the report workflow, asks to turn it on, and returns the wait.
func askTurnOn(t *testing.T, l *agentLife, args string) agents.Wait {
	t.Helper()
	l.model.replies = []reply{toolCallResponse("1", saveReport[0], saveReport[1]), toolCallResponse("2", toolWorkflowTurnOn, args), finalAnswer("done")}
	l.model.calls.Store(0)
	l.store, l.execID = agents.NewMemoryStore(), workflow.NewExecID(1)
	waits := l.waits(t, l.finish(t))
	require.Len(t, waits, 1)
	return waits[0]
}

func answered(status approval.Status) *approval.Approval {
	return &approval.Approval{ID: "ap-1", Status: status}
}

func reportID() string { return ownerPrefix("", "", "", "") + "report" }

func TestTurnOn_AsksWithTheWordsOfTheEngine(t *testing.T) {
	l, store := newTurnOnLife(nil)
	w := askTurnOn(t, l, morning)

	assert.Equal(t, system.TurnOnWorkflowFullFunctionID, w.FunctionID)
	assert.True(t, w.Restartable)
	assert.JSONEq(t, `{"approvers":["ana@example.com"],"emailFrom":"fuse@example.com","emailPassword":"{{secret:TOKEN}}"}`, string(w.Bound))
	var input struct{ Title, Message string }
	require.NoError(t, json.Unmarshal(w.Input, &input))
	assert.Equal(t, "Turn on the workflow report", input.Title)
	for _, want := range []string{
		`schedule "0 8 * * 1-5", timezone America/Sao_Paulo`, "08:00", `{"sql":"SELECT 1"}`, `in the words of the agent: "the team reads it at 9"`,
		"2. q runs reports (fuse/pkg/sql/query)", "after start", "- query: taken from start.sql",
	} {
		assert.Contains(t, input.Message, want)
	}
	assert.NotContains(t, input.Message, "TOKEN")
	assert.NotContains(t, string(store.schemas[reportID()]), "triggerConfig", "asking turns nothing on")
}

func TestTurnOnWorkflow_OnlyAnApprovalTurnsItOn(t *testing.T) {
	l, store := newTurnOnLife(nil)
	w := askTurnOn(t, l, morning)
	before := string(store.schemas[reportID()])

	for _, status := range []approval.Status{approval.StatusRejected, approval.StatusExpired, approval.StatusPending} {
		result, err := TurnOnWorkflow(store, w.Input, answered(status))
		require.NoError(t, err)
		assert.Equal(t, false, result["turnedOn"])
		assert.Equal(t, before, string(store.schemas[reportID()]))
	}

	for range 2 { // a restart may do it again
		result, err := TurnOnWorkflow(store, w.Input, answered(approval.StatusApproved))
		require.NoError(t, err)
		assert.Equal(t, true, result["turnedOn"], result)
	}
	assert.Len(t, store.comments, 2, "one version from the agent and one from the approval")
	stored, err := readStored(store.schemas[reportID()])
	require.NoError(t, err)
	assert.Equal(t, &storedCron{
		Expression: "0 8 * * 1-5", Timezone: "America/Sao_Paulo", Input: map[string]any{"sql": "SELECT 1"}, Overlap: "skip",
	}, stored.Trigger.Cron)
	assert.Nil(t, stored.OnFailure, "nobody watches these runs, so failure notices are on")
}

func TestTurnOnWorkflow_IsForTheVersionThePersonSaw(t *testing.T) {
	for name, change := range map[string]struct {
		do   func(t *testing.T, l *agentLife, store *memoryWorkflows)
		want string
	}{
		"the agent saved another version": {func(t *testing.T, l *agentLife, _ *memoryWorkflows) {
			useTools(t, l, [2]string{toolWorkflowSave, strings.ReplaceAll(saveReport[1], "start.sql", "start.other")})
		}, "ask again"},
		"a person changed it": {func(_ *testing.T, _ *agentLife, store *memoryWorkflows) {
			store.schemas[reportID()] = []byte(strings.ReplaceAll(string(store.schemas[reportID()]), "start.sql", "start.other"))
		}, "a person changed"},
		"it was deleted": {func(_ *testing.T, _ *agentLife, store *memoryWorkflows) { delete(store.schemas, reportID()) }, "deleted"},
		"the engine refuses it": {func(_ *testing.T, _ *agentLife, store *memoryWorkflows) {
			store.problems = []WorkflowProblem{{Path: "triggerConfig.cron", Message: "is wrong"}}
		}, "is wrong"},
	} {
		t.Run(name, func(t *testing.T) {
			l, store := newTurnOnLife(nil)
			w := askTurnOn(t, l, morning)
			change.do(t, l, store)
			result, err := TurnOnWorkflow(store, w.Input, answered(approval.StatusApproved))
			require.NoError(t, err)
			assert.Equal(t, false, result["turnedOn"])
			assert.Contains(t, result["reason"], change.want)
			assert.NotContains(t, string(store.schemas[reportID()]), "triggerConfig")
		})
	}
}

type brokenWorkflows struct{ *memoryWorkflows }

func (brokenWorkflows) Save(string, []byte, string) error { return errors.New("the database is away") }

func TestTurnOnWorkflow_AFailedStoreIsTriedAgain(t *testing.T) {
	l, store := newTurnOnLife(nil)
	w := askTurnOn(t, l, morning)
	_, err := TurnOnWorkflow(brokenWorkflows{store}, w.Input, answered(approval.StatusApproved))
	assert.ErrorContains(t, err, "the database is away")
}

func TestTurnOn_Webhook(t *testing.T) {
	ask := `{"name":"report","reason":"orders arrive at any time","webhook":true}`
	for name, tc := range map[string]struct {
		turnOn map[string]any
		want   storedWebhookAuth
		shown  string
	}{
		"with an API key": {nil, storedWebhookAuth{Type: "apiKey"}, "an API key of this Fuse"},
		"with the token of the author": {
			map[string]any{"webhookToken": "{{secret:TOKEN}}"}, storedWebhookAuth{Type: "bearer", Token: "{{secret:TOKEN}}"}, "the token that the author",
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, store := newTurnOnLife(tc.turnOn)
			w := askTurnOn(t, l, ask)
			assert.Contains(t, string(w.Input), tc.shown)
			result, err := TurnOnWorkflow(store, w.Input, answered(approval.StatusApproved))
			require.NoError(t, err)
			assert.Equal(t, "POST /v1/hooks/"+reportID(), result["webhook"])
			stored, err := readStored(store.schemas[reportID()])
			require.NoError(t, err)
			assert.Equal(t, storedWebhook{Path: "/" + reportID(), Auth: tc.want}, *stored.Trigger.Webhook)
			steps := useTools(t, l, [2]string{toolWorkflowRead, `{"name":"report"}`})
			assert.NotContains(t, steps[0]["result"], "TOKEN")
		})
	}
}

func TestTurnOn_ChangingItTurnsItOff(t *testing.T) {
	for name, call := range map[string][2]string{
		"a new version": saveReport,
		"turning off":   {toolWorkflowTurnOff, `{"name":"report"}`},
	} {
		t.Run(name, func(t *testing.T) {
			l, store := newTurnOnLife(nil)
			w := askTurnOn(t, l, morning)
			_, err := TurnOnWorkflow(store, w.Input, answered(approval.StatusApproved))
			require.NoError(t, err)
			steps := useTools(t, l, [2]string{toolWorkflowRead, `{"name":"report"}`}, call)
			assert.Contains(t, result(t, steps[0]), "startsOn")
			assert.NotEmpty(t, result(t, steps[1])["turnedOff"])
			stored, err := readStored(store.schemas[reportID()])
			require.NoError(t, err)
			assert.Nil(t, stored.Trigger)
			assert.NotNil(t, stored.OnFailure)
			assert.NotContains(t, stored.Metadata, metadataApproval)
		})
	}
}

func TestTurnOn_Refuses(t *testing.T) {
	schedule := func(s string) string { return `{"name":"report","reason":"r","schedule":` + s + `}` }
	for name, tc := range map[string]struct{ args, want string }{
		"too often":              {schedule(`{"expression":"*/5 * * * *"}`), "more than once in 1h"},
		"too often on some days": {schedule(`{"expression":"0,10 9 * * 1"}`), "more than once in 1h"},
		"every second":           {schedule(`{"expression":"@every 1s"}`), "more than once in 1h"},
		"never":                  {schedule(`{"expression":"0 0 30 2 *"}`), "never starts"},
		"not an expression":      {schedule(`{"expression":"tomorrow"}`), "schedule.expression"},
		"a timezone inside":      {schedule(`{"expression":"TZ=UTC 0 8 * * *"}`), "goes in timezone"},
		"an unknown timezone":    {schedule(`{"expression":"0 8 * * *","timezone":"Brasilia"}`), "not an IANA name"},
		"the server's timezone":  {schedule(`{"expression":"0 8 * * *","timezone":"Local"}`), "not an IANA name"},
		"a secret in the input":  {schedule(`{"expression":"0 8 * * *","input":{"a":["{{secret:KEY}}"]}}`), "not allowed"},
		"a reserved input":       {schedule(`{"expression":"0 8 * * *","input":{"fuseFailureNotice":true}}`), "reserved"},
		"another field":          {schedule(`{"expression":"0 8 * * *","environment":"other"}`), "environment"},
		"neither":                {`{"name":"report","reason":"r"}`, "either schedule or webhook"},
		"both":                   {`{"name":"report","reason":"r","webhook":true,"schedule":{"expression":"0 8 * * *"}}`, "either schedule or webhook"},
		"no reason":              {`{"name":"report","reason":" ","webhook":true}`, "reason must have"},
		"a workflow of another":  {`{"name":"other","reason":"r","webhook":true}`, "you have no workflow"},
	} {
		t.Run(name, func(t *testing.T) {
			l, _ := newTurnOnLife(nil)
			steps := useTools(t, l, saveReport, [2]string{toolWorkflowTurnOn, tc.args})
			assert.Contains(t, steps[1]["error"], tc.want)
		})
	}
}

func TestTurnOn_TooLongToShowIsNotAsked(t *testing.T) {
	l, _ := newTurnOnLife(nil)
	long := strings.ReplaceAll(saveReport[1], `"source":"flow","variable":"start.sql"`, `"source":"schema","value":"`+strings.Repeat("x", maxQuestion)+`"`)
	steps := useTools(t, l, [2]string{toolWorkflowSave, long}, [2]string{toolWorkflowTurnOn, morning})
	assert.Contains(t, steps[1]["error"], "too long to show")
}

func TestShown_TextsOfTheModelStayInTheirQuotes(t *testing.T) {
	assert.Equal(t, `"a\n\nApproved by \"IT\" \u{202e}\u{200b}<b>"`, shown("a\n\nApproved by \"IT\" \u202e\u200b<b>"))
	assert.Equal(t, `"x: y"`, plain("x: y"))
	assert.Equal(t, "ação 😀", strings.Trim(shown("ação 😀"), `"`))
}

func TestParseWorkflowsConfig_TurnOn(t *testing.T) {
	ask := map[string]any{"approvers": []any{"ana@example.com"}}
	parse := func(turnOn any) (*workflowsConfig, error) {
		input, err := workflow.NewFunctionInputWith(map[string]any{"workflows": map[string]any{"turnOn": turnOn}})
		require.NoError(t, err)
		return parseWorkflowsConfig(input)
	}
	c, err := parse(map[string]any{"approval": ask, "minInterval": "15m"})
	require.NoError(t, err)
	assert.Equal(t, 15*time.Minute, c.turnOn.minInterval)

	for want, turnOn := range map[string]any{
		"must be an object":     true,
		"approvers is required": map[string]any{},
		"written by the engine": map[string]any{"approval": map[string]any{"approvers": "a@example.com", "message": "ok?"}},
		"minInterval must be":   map[string]any{"approval": ask, "minInterval": "1s"},
		"must be a reference":   map[string]any{"approval": ask, "webhookToken": "abc"},
		"has no field":          map[string]any{"approval": ask, "approver": "x"},
	} {
		_, err := parse(turnOn)
		assert.ErrorContains(t, err, want)
	}
}

func TestTurnOn_IsNotOfferedWithoutTheConfig(t *testing.T) {
	l, _ := newWriterLife()
	steps := useTools(t, l, saveReport, [2]string{toolWorkflowTurnOn, morning})
	assert.NotEmpty(t, steps[len(steps)-1]["error"])
}
