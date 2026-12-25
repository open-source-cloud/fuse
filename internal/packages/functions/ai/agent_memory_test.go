package ai

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// about sends a message of a conversation with a person the agent remembers.
func (c *agentChat) about(t *testing.T, workflowID, person, conversation, text string) workflow.FunctionOutput {
	t.Helper()
	c.input["memory"] = person
	return receive(t, c.send(t, chatMessage{workflowID: workflowID, schemaID: "s", environment: "prod", conversation: conversation, text: text}))
}

func (c *agentChat) ofAna(t *testing.T) []string {
	t.Helper()
	found, err := c.store.Recall(context.Background(), agents.MemoryKey{Environment: "prod", SchemaID: "s", ID: "ana"}, 100)
	require.NoError(t, err)
	said := make([]string, 0, len(found))
	for _, m := range found {
		said = append(said, m.Author+": "+m.Text)
	}
	return said
}

func TestAgentMemory_CrossesConversations(t *testing.T) {
	m := &fakeModel{replies: []reply{toolCallResponse("1", "test__read", `{"secret":"x"}`), finalAnswer("Your invoice\n- is number 7"), finalAnswer("It was 7")}}
	c := newChat(m)

	c.about(t, "wf-1", "ana", "monday", "where is my invoice?")
	c.about(t, "wf-2", "ana", "friday", "which number had the invoice?")

	assert.Equal(t, []string{"user: which number had the invoice?"}, texts(m.requests[2])[1:], "nothing of the other conversation itself")
	note := contentText(m.requests[2].turns[0])
	assert.Contains(t, note, "user: where is my invoice?\n")
	assert.Contains(t, note, "you: Your invoice - is number 7", "one line per message")
	assert.Empty(t, m.requests[2].system, "what people wrote stays out of the system prompt")
	assert.Equal(t, []string{
		"fuse_agent: It was 7", "user: which number had the invoice?",
		"fuse_agent: Your invoice\n- is number 7", "user: where is my invoice?",
	}, c.ofAna(t), "only what was said, no tool calls")
}

func TestAgentMemory_BelongsToOnePersonAndIsOff(t *testing.T) {
	for name, person := range map[string]string{"another person": "bob", "off": ""} {
		t.Run(name, func(t *testing.T) {
			m := &fakeModel{replies: []reply{finalAnswer("noted"), finalAnswer("who?")}}
			c := newChat(m)
			c.about(t, "wf-1", "ana", "c1", "my name is Ana")

			c.about(t, "wf-2", person, "c2", "what is my name?")

			assert.Equal(t, []string{"user: what is my name?"}, texts(m.requests[1]))
			assert.Equal(t, person != "", assert.ObjectsAreEqual("load_memory", m.requests[1].tools[0].Name))
			assert.Len(t, c.ofAna(t), 2)
		})
	}
}

func TestAgentMemory_DoesNotRepeatTheConversation(t *testing.T) {
	m := &fakeModel{replies: []reply{finalAnswer("ok")}, repeat: true}
	c := newChat(m)
	c.input["maxContextTokens"] = 400
	c.about(t, "wf-1", "ana", "c1", "pizza "+strings.Repeat("x", 1700))
	c.about(t, "wf-2", "ana", "c1", "pizza again")

	c.about(t, "wf-3", "ana", "c1", "pizza?")

	read := texts(m.requests[2])
	require.Len(t, read, 4)
	assert.Equal(t, []string{"user: pizza again", "model: ok"}, read[:2])
	assert.Contains(t, read[2], "user: pizza xxx", "a turn that no longer fits is found in the memory")
	assert.NotContains(t, read[2], "pizza again")
}

func TestAgentMemory_CanBeSearched(t *testing.T) {
	m := &fakeModel{replies: []reply{
		finalAnswer("Noted, you like blue"),
		toolCallResponse("1", "load_memory", `{"query":"blue"}`), finalAnswer("blue"),
	}}
	c := newChat(m)
	c.about(t, "wf-1", "ana", "c1", "my colour is blue")

	out := c.about(t, "wf-2", "ana", "c2", "hello")

	assert.Equal(t, []string{"user: hello"}, texts(m.requests[1]), "nothing fits this message")
	memories, _ := m.requests[2].toolResult(t).Response["memories"].([]any)
	require.Len(t, memories, 2)
	assert.Equal(t, "Noted, you like blue", memories[0].(map[string]any)["text"], "the newest one first")
	assert.Equal(t, "you", memories[0].(map[string]any)["author"])
	assert.Equal(t, "load_memory", out.Data["steps"].([]map[string]any)[0]["tool"])
}

func TestAgentMemory_AFailedRunIsNotRemembered(t *testing.T) {
	c := newChat(&fakeModel{replies: []reply{{err: assert.AnError}}})

	c.about(t, "wf-1", "ana", "c1", "broken")

	assert.Empty(t, c.ofAna(t))
}

func TestAgentMemory_HasLimits(t *testing.T) {
	m := &fakeModel{replies: []reply{finalAnswer("ok")}, repeat: true}
	c := newChat(m)

	c.about(t, "wf-1", "ana", "c1", "word "+strings.Repeat("é", 5000))
	c.about(t, "wf-2", "ana", "c2", "word")
	out := c.about(t, "wf-3", strings.Repeat("a", 129), "c1", "hi")

	assert.Len(t, []rune(c.ofAna(t)[3]), len("user: ")+maxMemoryLength+len("..."))
	assert.Less(t, len([]rune(contentText(m.requests[1].turns[0]))), maxNotedLength+400)
	assert.Contains(t, out.Data["error"], "128")
}
