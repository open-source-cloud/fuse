package workflow

import (
	"errors"
	"fmt"
)

// agentConversationInput is the input that gives an agent node its memory of earlier messages.
const agentConversationInput = "conversation"

// ErrInvalidChat is returned when the chat block of a schema cannot be served.
var ErrInvalidChat = errors.New("invalid chat settings")

// ChatConfig lets people and apps talk to the agents of a workflow, at /v1/chat/{schemaID}
// (ADR-0072). A schema without it, or with enabled false, is not served there.
type ChatConfig struct {
	Enabled bool `json:"enabled"`
	// Environment is where the executions run. Empty means the engine's default.
	Environment string `json:"environment,omitempty"`
	// ShowTools also gives the caller the tool calls of the agent, with their arguments and results.
	ShowTools bool `json:"showTools,omitempty"`
}

// Clone returns a copy of the settings, or nil.
func (c *ChatConfig) Clone() *ChatConfig {
	if c == nil {
		return nil
	}
	clone := *c
	return &clone
}

// CheckChat refuses a chat block on a workflow whose agents would not remember the conversation.
func (f *GraphSchema) CheckChat() error {
	if f.Chat == nil || !f.Chat.Enabled {
		return nil
	}
	agents := f.agentNodes()
	for _, e := range f.Edges {
		if e == nil || !agents[e.To] {
			continue
		}
		for _, m := range e.Input {
			if m.MapTo == agentConversationInput {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: map the contextId of the trigger to the %s input of an %s node", ErrInvalidChat, agentConversationInput, agentFunctionID)
}

// HasAgents reports whether the workflow has an agent node.
func (f *GraphSchema) HasAgents() bool { return len(f.agentNodes()) > 0 }

func (f *GraphSchema) agentNodes() map[string]bool {
	nodes := make(map[string]bool)
	for _, n := range f.Nodes {
		if n != nil && n.Function == agentFunctionID {
			nodes[n.ID] = true
		}
	}
	return nodes
}
