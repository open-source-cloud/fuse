package workflow

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/system"
	"github.com/stretchr/testify/assert"
)

func TestGraphSchema_CheckA2A(t *testing.T) {
	question := func(node, prompt string) []A2AQuestion { return []A2AQuestion{{Node: node, Prompt: prompt}} }
	tests := []struct {
		name string
		a2a  *A2AConfig
		ok   bool
	}{
		{"not published", nil, true},
		{"switched off", &A2AConfig{Output: "missing"}, true},
		{"published", &A2AConfig{Enabled: true, Description: "d", Output: "start.text", Questions: question("ask", "Which year?")}, true},
		{"no description", &A2AConfig{Enabled: true}, false},
		{"output of a node that does not exist", &A2AConfig{Enabled: true, Description: "d", Output: "missing.text"}, false},
		{"question on another kind of node", &A2AConfig{Enabled: true, Description: "d", Questions: question("start", "x")}, false},
		{"question on a node that does not exist", &A2AConfig{Enabled: true, Description: "d", Questions: question("missing", "x")}, false},
		{"question without a prompt", &A2AConfig{Enabled: true, Description: "d", Questions: question("ask", " ")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema := &GraphSchema{A2A: tt.a2a, Nodes: []*NodeSchema{
				{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "ask", Function: system.WaitFullFunctionID},
			}}
			err := schema.CheckA2A()
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrInvalidA2A)
			}
		})
	}
}

func TestGraphSchema_CloneKeepsA2A(t *testing.T) {
	schema := &GraphSchema{ID: "s", A2A: &A2AConfig{Enabled: true, Questions: []A2AQuestion{{Node: "ask", Prompt: "p"}}}}
	clone := schema.Clone()
	assert.Equal(t, schema.A2A, clone.A2A)
	clone.A2A.Questions[0].Prompt = "changed"
	assert.Equal(t, "p", schema.A2A.Questions[0].Prompt)
}
