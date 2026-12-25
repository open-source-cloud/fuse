package ai

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Other agents (ADR-0073). A node can name workflows that are agents of their own, and the model
// writes to them as it would to a colleague. Asking is a slow tool: the engine runs the other
// workflow, with its own limits and trace, and the agent goes on when the answer is there.

const (
	// maxPeerAgents caps the agents one node may name.
	maxPeerAgents = 16
	// messageInput is the only thing the model writes.
	messageInput = "message"
	// peerContextPrefix starts the ids of conversations between agents.
	peerContextPrefix = "agent-"
)

// peerAgent is one entry of the agents input.
type peerAgent struct {
	schemaID, name, description string
}

// parsePeerAgents reads and validates the agents input.
func parsePeerAgents(input *workflow.FunctionInput) ([]peerAgent, error) {
	raw := input.GetAnySliceOrDefault("agents", nil)
	if len(raw) > maxPeerAgents {
		return nil, fmt.Errorf("agents: at most %d entries", maxPeerAgents)
	}
	found := make([]peerAgent, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("agents[%d]: must be an object", i)
		}
		var p peerAgent
		p.schemaID, _ = m["schemaId"].(string)
		p.name, _ = m["name"].(string)
		p.description, _ = m["description"].(string)
		if p.schemaID == "" || strings.TrimSpace(p.description) == "" {
			return nil, fmt.Errorf("agents[%d]: schemaId and description are required", i)
		}
		p.name = cmp.Or(p.name, p.schemaID)
		if !bindingName.MatchString(p.name) {
			return nil, fmt.Errorf("agents[%d]: name must have 1 to 64 letters, digits, _ or -", i)
		}
		if _, dup := seen[p.name]; dup {
			return nil, fmt.Errorf("agents[%d]: the name %s is used twice", i, p.name)
		}
		seen[p.name] = struct{}{}
		found = append(found, p)
	}
	return found, nil
}

// addPeerAgents offers the other agents as tools.
func (e *agentExecutor) addPeerAgents() error {
	for _, p := range e.peers {
		if e.findTool(p.name) != nil {
			return fmt.Errorf("agents: the name %s is already used by a tool", p.name)
		}
		t := e.addFunctionTool(ToolDescriptor{
			FunctionID: system.AskAgentFullFunctionID, MangledName: p.name, Slow: true,
			Description: "Ask another agent, and get its answer. It knows only what you write to it, now and earlier. " + p.description,
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{messageInput: map[string]any{"type": "string", "description": "What you want from the other agent, with everything it needs to know"}},
				"required":   []string{messageInput},
			},
		})
		t.id = system.AskAgentFullFunctionID + ":" + p.schemaID
		t.call = func(context.Context, string, map[string]any) toolOutcome { return toolOutcome{err: toolCrashed} } // the engine runs it
		t.slow.bound = map[string]any{"schemaId": p.schemaID}
		t.slow.contextID = e.peerContext(p.schemaID)
	}
	return nil
}

// peerContext is the conversation this agent has with another one. It goes on for as long as the
// conversation it is part of, or for one run without one.
func (e *agentExecutor) peerContext(schemaID string) string {
	scope := []string{"run", e.wfID.String(), e.execID.String(), schemaID}
	if e.chat != nil {
		scope = []string{"conversation", e.chat.key.User, e.chat.key.ID, schemaID}
	}
	sum := sha256.Sum256([]byte(strings.Join(scope, "\x00")))
	return peerContextPrefix + hex.EncodeToString(sum[:])
}

// askInput is the trigger input of the other workflow. It is the same as for a message that comes
// over the chat API or A2A, so one workflow can serve all of them.
func askInput(call agents.ToolCall, execID workflow.ExecID, contextID string, args map[string]any) (map[string]any, error) {
	text, _ := args[messageInput].(string)
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%s is required", messageInput)
	}
	return map[string]any{"input": map[string]any{
		"message": text, "contextId": contextID, "messageId": execID.String(), "data": map[string]any{},
		"askedBy": call.Run.WorkflowID.String(),
	}}, nil
}
