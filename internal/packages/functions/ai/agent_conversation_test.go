package ai

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// agentChat sends messages to one agent node, each in its own workflow, like the messages of a chat.
type agentChat struct {
	store *agents.MemoryStore
	live  *agents.Live
	model llm.Provider
	tools ToolRegistry
	input map[string]any
	last  agents.RunKey
}

func newChat(m llm.Provider) *agentChat {
	return &agentChat{store: agents.NewMemoryStore(), live: &agents.Live{}, model: m, tools: &countingTools{life: &agentLife{}}, input: map[string]any{}}
}

type chatMessage struct{ workflowID, schemaID, environment, conversation, text string }

func (c *agentChat) send(t *testing.T, m chatMessage) <-chan workflow.FunctionOutput {
	t.Helper()
	values := map[string]any{"input": m.text, "conversation": m.conversation}
	for k, v := range c.input {
		values[k] = v
	}
	input, err := workflow.NewFunctionInputWith(values)
	require.NoError(t, err)
	fn := makeAgentFunction(llm.NewStaticRegistry(map[string]llm.Provider{"stub": c.model}, "stub"), c.tools, NopUsageRecorder{}, Options{Agents: c.store, Live: c.live})
	done := make(chan workflow.FunctionOutput, 1)
	execInfo := workflow.NewExecutionInfo(workflow.ID(m.workflowID), workflow.NewExecID(1), m.environment, input)
	execInfo.SchemaID = m.schemaID
	c.last = agents.RunKey{WorkflowID: execInfo.WorkflowID, ExecID: execInfo.ExecID}
	execInfo.Finish = func(out workflow.FunctionOutput) { done <- out }
	_, err = fn(execInfo)
	require.NoError(t, err)
	return done
}

func (c *agentChat) say(t *testing.T, workflowID, text string) workflow.FunctionOutput {
	t.Helper()
	return receive(t, c.send(t, chatMessage{workflowID: workflowID, schemaID: "s", environment: "prod", conversation: "c1", text: text}))
}

func texts(r request) []string {
	found := make([]string, 0, len(r.turns))
	for _, c := range r.turns {
		found = append(found, c.Role+": "+contentText(c))
	}
	return found
}

func TestAgentConversation_RemembersEarlierMessages(t *testing.T) {
	m := &fakeModel{replies: []reply{toolCallResponse("1", "test__read", `{}`), finalAnswer("two rows"), finalAnswer("the first one")}}
	c := newChat(m)

	c.say(t, "wf-1", "how many?")
	out := c.say(t, "wf-2", "which one?")

	assert.Equal(t, "the first one", out.Data["output"])
	require.Len(t, m.requests, 3)
	assert.Equal(t, []string{"user: how many?", "model: ", "user: ", "model: two rows", "user: which one?"}, texts(m.requests[2]))
	assert.Equal(t, "test__read", m.requests[2].turns[2].Parts[0].FunctionResponse.Name, "tool results are remembered too")
}

func TestAgentConversation_IsSeparatePerSchemaEnvironmentAndID(t *testing.T) {
	for name, other := range map[string]chatMessage{
		"schema":       {schemaID: "other", environment: "prod", conversation: "c1"},
		"environment":  {schemaID: "s", environment: "test", conversation: "c1"},
		"conversation": {schemaID: "s", environment: "prod", conversation: "c2"},
		"none":         {schemaID: "s", environment: "prod"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeModel{replies: []reply{finalAnswer("noted"), finalAnswer("who?")}}
			c := newChat(m)
			c.say(t, "wf-1", "my name is Ana")
			other.workflowID, other.text = "wf-2", "what is my name?"

			receive(t, c.send(t, other))

			assert.Equal(t, []string{"user: what is my name?"}, texts(m.requests[1]))
		})
	}
}

func TestAgentConversation_LimitsCountOnlyTheCurrentMessage(t *testing.T) {
	m := &fakeModel{replies: []reply{finalAnswer("a")}, repeat: true}
	c := newChat(m)
	c.input["maxIterations"] = 1

	for _, id := range []string{"wf-1", "wf-2", "wf-3"} {
		out := c.say(t, id, "again")
		assert.Equal(t, workflow.FunctionSuccess, out.Status)
	}
}

func TestAgentConversation_KeepsTheLatestTurnsThatFit(t *testing.T) {
	m := &fakeModel{replies: []reply{finalAnswer("a")}, repeat: true}
	c := newChat(m)
	c.input["maxContextTokens"] = 100
	c.say(t, "wf-1", strings.Repeat("x", 300))
	c.say(t, "wf-2", "short")

	c.say(t, "wf-3", strings.Repeat("y", 200))

	assert.Equal(t, []string{"user: short", "model: a", "user: " + strings.Repeat("y", 200)}, texts(m.requests[2]))
}

func TestAgentConversation_AFailedMessageIsNotRemembered(t *testing.T) {
	m := &fakeModel{replies: []reply{{err: assert.AnError}, finalAnswer("hi")}}
	c := newChat(m)

	out := c.say(t, "wf-1", "broken")
	require.Equal(t, workflow.FunctionError, out.Status)
	require.NoError(t, c.store.DropTurns(context.Background(), "wf-1", time.Now())) // the engine does it when the workflow ends
	c.say(t, "wf-2", "hello")

	assert.Equal(t, []string{"user: hello"}, texts(m.requests[1]))
}

// A message can come while an earlier one waits for hours, for example for an approval.
func TestAgentConversation_KnowsWhatIsStillOpen(t *testing.T) {
	m := &fakeModel{replies: []reply{toolCallResponse("1", "wait", `{"timeout":"1h"}`), finalAnswer("soon")}}
	c := newChat(m)
	c.tools = &slowTools{countingTools{life: &agentLife{}}}
	c.input["allowedTools"] = []any{system.WaitFullFunctionID}

	first := c.say(t, "wf-1", "ask the boss")
	second := c.say(t, "wf-2", "any news?")

	assert.Equal(t, workflow.FunctionWaiting, first.Status)
	assert.Equal(t, "soon", second.Data["output"])
	require.Len(t, m.requests[1].turns, 2)
	assert.Contains(t, contentText(m.requests[1].turns[0]), "\n- ask the boss")
	assert.Equal(t, "any news?", m.requests[1].lastText())
}

func TestAgentConversation_RefusesALongID(t *testing.T) {
	c := newChat(&fakeModel{})

	out := receive(t, c.send(t, chatMessage{workflowID: "wf-1", conversation: strings.Repeat("c", 129), text: "hi"}))

	assert.Contains(t, out.Data["error"], "128")
}

// streamingModel writes its answer in pieces when it is asked to stream.
type streamingModel struct {
	fakeModel
	pieces   []string
	streamed bool
}

func (m *streamingModel) Model(context.Context, string) (model.LLM, error) { return m, nil }

func (m *streamingModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	m.streamed = stream
	return func(yield func(*model.LLMResponse, error) bool) {
		if stream {
			for _, piece := range m.pieces {
				if !yield(&model.LLMResponse{Content: genai.NewContentFromText(piece, genai.RoleModel), Partial: true}, nil) {
					return
				}
			}
		}
		m.replies = []reply{finalAnswer(strings.Join(m.pieces, ""))}
		m.requests = nil
		for resp, err := range m.fakeModel.GenerateContent(ctx, req, stream) {
			if !yield(resp, err) {
				return
			}
		}
	}
}

func TestAgentConversation_StreamsWhenSomebodyWatches(t *testing.T) {
	m := &streamingModel{pieces: []string{"Hel", "lo"}}
	c := newChat(m)

	assert.Equal(t, "Hello", c.say(t, "wf-1", "hi").Data["output"])
	assert.False(t, m.streamed)

	watch := c.live.Watch(agents.ConversationKey("prod", "s", "c1"))
	defer watch.Close()
	assert.Equal(t, "Hello", c.say(t, "wf-2", "hi").Data["output"])
	assert.True(t, m.streamed)
	draft, ok := watch.Draft("wf-2")
	require.True(t, ok)
	assert.Equal(t, "Hello", draft.Text)
	assert.Equal(t, 1, draft.Turn)
	stored, err := c.store.Events(context.Background(), agents.ConversationKey("prod", "s", "c1"), agents.EventFilter{})
	require.NoError(t, err)
	assert.Len(t, stored, 4, "the pieces are not saved")
}
