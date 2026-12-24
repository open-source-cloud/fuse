package ai

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Conversations (ADR-0072). Each message is answered by its own run, with its own session. The run
// reads the earlier turns of the conversation and adds its own once it has an answer.

const (
	// defaultConversationTokens bounds what a run reads of a conversation when the node sets no
	// maxContextTokens. A conversation has no natural end, so it always needs a limit.
	defaultConversationTokens = 32_000
	// maxConversationEvents bounds how much of a conversation is loaded.
	maxConversationEvents = 1_000
	// maxOpenMessages and maxOpenMessageLength bound the note about messages still being answered.
	maxOpenMessages      = 10
	maxOpenMessageLength = 500
	// generatedCallID starts the ids adk-go gives to calls whose model sent none. It removes them
	// again from what it sends to a model.
	generatedCallID = "adk-"
)

// agentConversation is the conversation a run belongs to. A nil one is a run without a conversation.
type agentConversation struct {
	store   agents.Store
	live    *agents.Live
	key     agents.SessionKey
	run     *agentRun
	budget  int
	earlier [][]*genai.Content // the turns before this one, oldest first
	ids     [][]string         // the ids of the events of each earlier turn
	open    *genai.Content     // the messages other runs are still answering
}

// openConversation joins the run to the conversation named by id and loads its earlier turns.
func openConversation(ctx context.Context, opts Options, run *agentRun, execInfo *workflow.ExecutionInfo, id, message string, budget int) (*agentConversation, error) {
	if id == "" {
		return nil, nil
	}
	if len(id) > agents.MaxConversationID {
		return nil, fmt.Errorf("conversation is longer than %d characters", agents.MaxConversationID)
	}
	if budget <= 0 {
		budget = defaultConversationTokens
	}
	c := &agentConversation{
		store: opts.Agents, live: opts.Live, run: run, budget: budget,
		key: agents.ConversationKey(execInfo.Environment, execInfo.SchemaID, id),
	}
	// PostgreSQL has no text with a zero byte.
	turn := agents.Turn{Conversation: c.key, Run: run.key, Message: strings.ReplaceAll(message, "\x00", ""), StartedAt: time.Now()}
	if err := c.store.StartTurn(ctx, turn); err != nil {
		return nil, fmt.Errorf("start turn: %w", err)
	}
	stored, err := run.sessions.Get(ctx, &session.GetRequest{
		AppName: c.key.App, UserID: c.key.User, SessionID: c.key.ID, NumRecentEvents: maxConversationEvents,
	})
	if err != nil {
		return nil, fmt.Errorf("load conversation: %w", err)
	}
	c.addEarlier(stored.Session.Events())
	open, err := c.store.Turns(ctx, c.key, agents.TurnFilter{OpenOnly: true})
	if err != nil {
		return nil, fmt.Errorf("load open turns: %w", err)
	}
	c.addOpen(open)
	return c, nil
}

// addEarlier groups the stored events into turns. A turn starts with a message of the user.
func (c *agentConversation) addEarlier(events session.Events) {
	for event := range events.All() {
		content := event.Content
		if content == nil {
			continue
		}
		dropGeneratedIDs(content)
		if content.Role != genai.RoleModel && !hasToolResult(content) {
			c.earlier = append(c.earlier, []*genai.Content{content})
			c.ids = append(c.ids, []string{event.ID})
		} else if n := len(c.earlier); n > 0 { // the rest of a turn whose start was not loaded is left out
			c.earlier[n-1] = append(c.earlier[n-1], content)
			c.ids[n-1] = append(c.ids[n-1], event.ID)
		}
	}
}

// addOpen tells the model what other runs are working on, so it does not say that a message was
// never received, or do the work again.
func (c *agentConversation) addOpen(turns []agents.Turn) {
	var b strings.Builder
	for _, t := range slices.Backward(turns) {
		if t.Run.WorkflowID == c.run.key.WorkflowID {
			continue
		}
		message := []rune(t.Message)
		if len(message) > maxOpenMessageLength {
			message = append(message[:maxOpenMessageLength], []rune("...")...)
		}
		fmt.Fprintf(&b, "\n- %s", string(message))
		if strings.Count(b.String(), "\n- ") >= maxOpenMessages {
			break
		}
	}
	if b.Len() > 0 {
		c.open = genai.NewContentFromText("(Note from the system, not from the user: you are still working on these earlier messages, "+
			"and their answers will come on their own. Do not start that work again.)"+b.String(), genai.RoleUser)
	}
}

// before puts as many of the latest turns as fit in the budget in front of the run's own contents.
func (c *agentConversation) before(system *genai.Content, own []*genai.Content) []*genai.Content {
	if c == nil {
		return own
	}
	if c.open != nil {
		own = append([]*genai.Content{c.open}, own...)
	}
	return append(slices.Concat(c.earlier[c.firstTurn(system, own):]...), own...)
}

// firstTurn returns the index of the oldest turn that fits in the budget with everything after it.
func (c *agentConversation) firstTurn(system *genai.Content, own []*genai.Content) int {
	left := c.budget - estimateTokens(append([]*genai.Content{system}, own...)...)
	start := len(c.earlier)
	for start > 0 {
		if left -= estimateTokens(c.earlier[start-1]...); left < 0 {
			break
		}
		start--
	}
	return start
}

// reads returns the ids of the events the first model call reads of the conversation.
func (c *agentConversation) reads(system *genai.Content, own []*genai.Content) map[string]bool {
	if c == nil {
		return nil
	}
	ids := make(map[string]bool)
	for _, id := range slices.Concat(c.ids[c.firstTurn(system, own):]...) {
		ids[id] = true
	}
	return ids
}

// watched reports whether somebody is looking at the conversation, so the answer is worth streaming.
func (c *agentConversation) watched() bool { return c != nil && c.live.Watched(c.key) }

// draft shows the text of the turn the model is writing.
func (c *agentConversation) draft(text string) {
	if c != nil {
		c.live.Publish(c.key, agents.Draft{Run: c.run.key, Turn: c.run.turn, Text: text})
	}
}

// changed says that the run saved something.
func (c *agentConversation) changed() {
	if c != nil {
		c.live.Wake(c.key)
	}
}

// finish adds the turns of the run to the conversation.
func (c *agentConversation) finish(ctx context.Context) error {
	if c == nil {
		return nil
	}
	defer c.changed()
	ctx = context.WithoutCancel(ctx)
	events, err := c.store.Events(ctx, c.run.session, agents.EventFilter{})
	if err != nil {
		return fmt.Errorf("load the turns of the run: %w", err)
	}
	return c.store.EndTurn(ctx, c.run.key, time.Now(), events)
}

func hasToolResult(c *genai.Content) bool {
	return slices.ContainsFunc(c.Parts, func(p *genai.Part) bool { return p != nil && p.FunctionResponse != nil })
}

// dropGeneratedIDs does for the earlier turns what adk-go does for the turns of the run itself.
func dropGeneratedIDs(c *genai.Content) {
	for _, p := range c.Parts {
		switch {
		case p == nil:
		case p.FunctionCall != nil && strings.HasPrefix(p.FunctionCall.ID, generatedCallID):
			p.FunctionCall.ID = ""
		case p.FunctionResponse != nil && strings.HasPrefix(p.FunctionResponse.ID, generatedCallID):
			p.FunctionResponse.ID = ""
		}
	}
}
