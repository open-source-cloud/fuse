package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGraphSchema_Answer(t *testing.T) {
	outputs := map[string]any{
		"agent": map[string]any{"output": "7 euros", "steps": []any{"internal"}},
		"note":  map[string]any{"saved": true},
	}
	nodes := []*NodeSchema{{ID: "agent", Function: agentFunctionID}, {ID: "note", Function: "fuse/pkg/debug/nil"}, {ID: "skipped", Function: "fuse/pkg/debug/nil"}}
	tests := []struct {
		name   string
		schema GraphSchema
		want   any
	}{
		{"the last agent", GraphSchema{Nodes: nodes[:1]}, "7 euros"},
		{"the last node", GraphSchema{Nodes: nodes, Edges: []*EdgeSchema{{From: "agent", To: "note"}}}, map[string]any{"saved": true}},
		{"a node with only an error path", GraphSchema{Nodes: nodes[:1], Edges: []*EdgeSchema{{From: "agent", To: "skipped", OnError: true}}}, "7 euros"},
		{"several ends", GraphSchema{Nodes: nodes}, map[string]any{"agent": "7 euros", "note": map[string]any{"saved": true}}},
		{"named by the schema", GraphSchema{Nodes: nodes, A2A: &A2AConfig{Output: "note.saved"}}, true},
		{"nothing ran", GraphSchema{Nodes: nodes[2:]}, map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.schema.Answer(outputs))
		})
	}
}
