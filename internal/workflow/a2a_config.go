package workflow

import (
	"errors"
	"fmt"
	"strings"
)

// waitFunctionID is the function whose nodes can ask the A2A caller for an answer.
const waitFunctionID = "system/wait"

// ErrInvalidA2A is returned when the a2a block of a schema cannot be served.
var ErrInvalidA2A = errors.New("invalid a2a settings")

// A2AConfig publishes a workflow as an agent that other agents call over the Agent2Agent protocol,
// at /a2a/{schemaID} (ADR-0063). A schema without it, or with enabled false, is not published.
type A2AConfig struct {
	Enabled bool `json:"enabled"`
	// Description tells other agents what this one does and when to use it.
	Description string `json:"description,omitempty"`
	// Environment is where the executions run. Empty means the engine's default.
	Environment string `json:"environment,omitempty"`
	// Output is the value the caller gets, as in a flow mapping: "node" or "node.field". Empty means
	// the output of the nodes with nothing after them.
	Output string `json:"output,omitempty"`
	// Questions are the wait nodes the caller answers. Any other wait is not shown to the caller.
	Questions []A2AQuestion `json:"questions,omitempty"`
}

// A2AQuestion is a system/wait node that the caller answers with its next message.
type A2AQuestion struct {
	Node string `json:"node"`
	// Prompt is the question the caller sees.
	Prompt string `json:"prompt"`
}

// Clone returns a copy of the settings, or nil.
func (c *A2AConfig) Clone() *A2AConfig {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Questions = append([]A2AQuestion(nil), c.Questions...)
	return &clone
}

// CheckA2A refuses an a2a block that names nodes the schema does not have, so the mistake shows
// when the schema is saved and not when another agent calls it.
func (f *GraphSchema) CheckA2A() error {
	if f.A2A == nil || !f.A2A.Enabled {
		return nil
	}
	if strings.TrimSpace(f.A2A.Description) == "" {
		return fmt.Errorf("%w: description is required, it tells other agents when to use this one", ErrInvalidA2A)
	}
	functions := make(map[string]string, len(f.Nodes))
	for _, n := range f.Nodes {
		if n != nil {
			functions[n.ID] = n.Function
		}
	}
	if f.A2A.Output != "" {
		node, _, _ := strings.Cut(f.A2A.Output, ".")
		if _, ok := functions[node]; !ok {
			return fmt.Errorf("%w: output names node %q, which does not exist", ErrInvalidA2A, node)
		}
	}
	for _, q := range f.A2A.Questions {
		if functions[q.Node] != waitFunctionID {
			return fmt.Errorf("%w: question node %q must be a %s node of the schema", ErrInvalidA2A, q.Node, waitFunctionID)
		}
		if strings.TrimSpace(q.Prompt) == "" {
			return fmt.Errorf("%w: the question of node %q needs a prompt", ErrInvalidA2A, q.Node)
		}
	}
	return nil
}
