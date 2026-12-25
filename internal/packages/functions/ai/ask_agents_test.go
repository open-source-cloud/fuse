package ai

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func billing(name string) map[string]any {
	return map[string]any{"schemaId": "billing", "name": name, "description": "Knows the invoices"}
}

// asked returns what the other agent would get as its trigger input.
func asked(t *testing.T, w agents.Wait) map[string]any {
	t.Helper()
	var args struct{ Input map[string]any }
	require.NoError(t, json.Unmarshal(w.Input, &args))
	return args.Input
}

func TestAskAgent_WritesToAnotherWorkflowAndReadsItsAnswer(t *testing.T) {
	l := newAgentLife(
		twoCalls(toolCallPart("1", "billing", `{"message":"open invoices of Ana?","schemaId":"other"}`), toolCallPart("2", "legal", `{"message":"may we send a reminder?"}`)),
		finalAnswer("done"),
	)
	l.input["agents"] = []any{billing(""), map[string]any{"schemaId": "legal", "description": "Knows the law"}}

	waits := l.waits(t, l.finish(t))

	require.Len(t, waits, 2, "agents asked in one turn work side by side")
	assert.Equal(t, system.AskAgentFullFunctionID, waits[0].FunctionID)
	assert.JSONEq(t, `{"schemaId":"billing"}`, string(waits[0].Bound), "the model does not choose the workflow")
	first := asked(t, waits[0])
	assert.Equal(t, "open invoices of Ana?", first["message"])
	assert.NotEqual(t, first["contextId"], asked(t, waits[1])["contextId"])

	l.answer(t, waits[0], map[string]any{"answer": "two"})
	l.answer(t, waits[1], map[string]any{"answer": "yes"})
	out := l.finish(t)
	assert.Equal(t, "done", out.Data["output"], out.Data)
	steps := out.Data["steps"].([]map[string]any)
	assert.Equal(t, system.AskAgentFullFunctionID+":billing", steps[0]["tool"])
	assert.Equal(t, map[string]any{"answer": "two"}, steps[0]["result"])
}

func TestAskAgent_AnEmptyMessageIsNotSent(t *testing.T) {
	l := newAgentLife(toolCallResponse("1", "billing", `{"message":" "}`), finalAnswer("sorry"))
	l.input["agents"] = []any{billing("")}

	out := l.finish(t)

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "message is required", out.Data["steps"].([]map[string]any)[0]["error"])
}

func TestAskAgent_KeepsOneConversationPerConversation(t *testing.T) {
	contextID := func(workflowID, conversation string) any {
		c := newChat(&fakeModel{replies: []reply{toolCallResponse("1", "billing", `{"message":"hi"}`)}})
		c.input["agents"] = []any{billing("")}
		out := receive(t, c.send(t, chatMessage{workflowID: workflowID, schemaID: "s", environment: "prod", conversation: conversation, text: "x"}))
		require.Equal(t, workflow.FunctionWaiting, out.Status, out.Data)
		waits, err := c.store.Waits(t.Context(), c.last)
		require.NoError(t, err)
		require.Len(t, waits, 1)
		return asked(t, waits[0])["contextId"]
	}

	assert.Equal(t, contextID("wf-1", "c1"), contextID("wf-2", "c1"), "the other agent remembers the earlier messages")
	assert.NotEqual(t, contextID("wf-1", "c1"), contextID("wf-2", "c2"))
	assert.NotEqual(t, contextID("wf-1", ""), contextID("wf-2", ""), "without a conversation each run has its own")
}

func TestParsePeerAgents_Refuses(t *testing.T) {
	for name, value := range map[string][]any{
		"not an object":  {"billing"},
		"no workflow":    {map[string]any{"description": "x"}},
		"no description": {map[string]any{"schemaId": "billing"}},
		"a bad name":     {billing("a name")},
		"a name twice":   {billing("x"), billing("x")},
		"too many":       make([]any, maxPeerAgents+1),
	} {
		t.Run(name, func(t *testing.T) {
			input, err := workflow.NewFunctionInputWith(map[string]any{"agents": value})
			require.NoError(t, err)

			_, err = parsePeerAgents(input)

			assert.ErrorContains(t, err, "agents")
		})
	}
}

func TestAskAgent_NameOfAnotherTool(t *testing.T) {
	l := newAgentLife(finalAnswer("x"))
	l.input["agents"] = []any{billing("test__read")}

	out := l.finish(t)

	assert.Contains(t, out.Data["error"], "already used")
}
