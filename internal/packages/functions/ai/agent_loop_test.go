package ai

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const sumCall = "fuse__pkg__logic__sum"

func bigResultTools() *fakeToolRegistry {
	return &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(string, *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			return workflow.NewFunctionResultSuccessWith(map[string]any{"text": strings.Repeat("x", 400)}), nil
		},
	}
}

func TestAgent_PromptsReachTheModelAsWritten(t *testing.T) {
	m := &fakeModel{replies: []reply{finalAnswer("ok")}}

	_, out := runAgent(t, registryWith(m), &fakeToolRegistry{}, map[string]any{
		"input":        "fill {name}",
		"systemPrompt": "Answer as {json} and keep {placeholders}",
		"temperature":  0.2,
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	require.Len(t, m.requests, 1)
	assert.Equal(t, "Answer as {json} and keep {placeholders}", m.requests[0].system, "nothing is expanded or added")
	require.Len(t, m.requests[0].turns, 1)
	assert.Equal(t, "fill {name}", m.requests[0].lastText())
	require.NotNil(t, m.requests[0].temperature)
	assert.InDelta(t, 0.2, *m.requests[0].temperature, 0.0001)
}

func TestAgent_ToolsOfOneTurnRunInOrder(t *testing.T) {
	m := &fakeModel{replies: []reply{
		{parts: []*genai.Part{
			toolCallPart("a", sumCall, `{"values":[1]}`),
			toolCallPart("b", "fuse__pkg__logic__rand", `{}`),
			toolCallPart("c", sumCall, `{"values":[2]}`),
		}},
		finalAnswer("done"),
	}}
	tools := &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor, randDescriptor}}

	_, out := runAgent(t, registryWith(m), tools, map[string]any{"input": "x"})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, []string{sumDescriptor.FunctionID, randDescriptor.FunctionID, sumDescriptor.FunctionID}, tools.invoked)
	assert.Len(t, out.Data["steps"], 3)
}

func TestAgent_PanickingToolIsReportedWithoutItsText(t *testing.T) {
	m := &fakeModel{replies: []reply{toolCallResponse("a", sumCall, `{}`), finalAnswer("sorry")}}
	tools := &fakeToolRegistry{
		descriptors: []ToolDescriptor{sumDescriptor},
		invoke: func(string, *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
			panic("leaky detail")
		},
	}

	_, out := runAgent(t, registryWith(m), tools, map[string]any{"input": "x"})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Contains(t, fmt.Sprint(out.Data["steps"]), "internal error")
	assert.NotContains(t, fmt.Sprint(out.Data["steps"])+m.requests[1].text(t), "leaky detail")
}

func TestAgent_UnreadableToolArgumentsAreAskedAgain(t *testing.T) {
	tests := []struct {
		name      string
		replies   []reply
		wantCalls int
		wantErr   bool
	}{
		{name: "recovers", replies: []reply{{err: openaimodel.ErrFunctionCallArgs}, finalAnswer("ok")}, wantCalls: 2},
		{name: "gives up", replies: []reply{{err: openaimodel.ErrFunctionCallArgs}}, wantCalls: 1 + maxArgumentRepairs, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeModel{replies: tt.replies, repeat: true}

			_, out := runAgent(t, registryWith(m), &fakeToolRegistry{}, map[string]any{"input": "x"})

			assert.Len(t, m.requests, tt.wantCalls)
			assert.Contains(t, m.requests[1].lastText(), "valid JSON object")
			assert.Equal(t, tt.wantErr, out.Status == workflow.FunctionError)
		})
	}
}

func TestAgent_ContextBudget(t *testing.T) {
	tests := []struct {
		name        string
		strategy    string
		replies     []reply
		wantSummary bool
	}{
		{
			name: "drop oldest",
			replies: []reply{
				toolCallResponse("a", sumCall, `{"n":1}`),
				toolCallResponse("b", sumCall, `{"n":2}`),
				finalAnswer("done"),
			},
		},
		{
			name:     "summarize",
			strategy: contextStrategySummarize,
			replies: []reply{
				toolCallResponse("a", sumCall, `{"n":1}`),
				toolCallResponse("b", sumCall, `{"n":2}`),
				finalAnswer("the first sum was long"),
				finalAnswer("done"),
			},
			wantSummary: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeModel{replies: tt.replies}

			_, out := runAgent(t, registryWith(m), bigResultTools(), map[string]any{
				"input": "the task", "maxContextTokens": 150, "contextStrategy": tt.strategy,
			})

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Equal(t, "done", out.Data["output"])
			last := m.requests[len(m.requests)-1]
			require.Len(t, last.turns, 3, "the task and the latest round are kept")
			assert.Equal(t, "b", last.toolResult(t).ID)
			assert.Contains(t, contentText(last.turns[0]), "the task")
			assert.Equal(t, tt.wantSummary, strings.Contains(contentText(last.turns[0]), "the first sum was long"))
			assert.Empty(t, last.system, "tool results never move into the system prompt")

			steps := out.Data["steps"].([]map[string]any)
			require.Len(t, steps, 3)
			assert.Equal(t, 2, steps[2]["droppedTurns"])
			assert.Equal(t, tt.wantSummary, steps[2]["summarized"] == true)
			assert.Equal(t, 2*len(tt.replies)+4, out.Data["usage"].(map[string]any)["totalTokens"], "the summary call counts in the usage")
		})
	}
}

func TestAgent_OutputSchemaCoercesTheAnswer(t *testing.T) {
	m := &fakeModel{replies: append([]reply{
		toolCallResponse("a", sumCall, `{}`),
		finalAnswer("the sum is 5"),
	}, respond(`{"sum":5}`)...)}

	_, out := runAgent(t, registryWith(m), &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor}}, map[string]any{
		"input":        "add 2 and 3",
		"systemPrompt": "be exact",
		"outputSchema": []any{map[string]any{"name": "sum", "type": "int", "required": true}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{"sum": float64(5)}, out.Data["output"])
	coerce := m.requests[2]
	assert.Equal(t, []string{respondToolName}, coerce.toolNames())
	assert.Equal(t, "be exact", coerce.system)
	require.Len(t, coerce.turns, 5, "task, tool call, tool result, answer and the request to respond")
	assert.Equal(t, "the sum is 5", contentText(coerce.turns[3]))
	assert.Equal(t, genai.RoleUser, coerce.turns[4].Role)
}
