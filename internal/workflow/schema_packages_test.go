package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGraphSchema_UsesPackage(t *testing.T) {
	agentWith := func(input string, value any) GraphSchema {
		return GraphSchema{
			Nodes: []*NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "agent", Function: agentFunctionID}},
			Edges: []*EdgeSchema{{ID: "e", From: "start", To: "agent", Input: []InputMapping{{Source: SourceSchema, Value: value, MapTo: input}}}},
		}
	}
	tests := map[string]struct {
		schema GraphSchema
		want   bool
	}{
		"a step":                          {GraphSchema{Nodes: []*NodeSchema{{ID: "a", Function: "acme/erp/find"}}}, true},
		"the undo of a step":              {GraphSchema{Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil", Undo: &UndoConfig{Function: "acme/erp/cancel"}}}}, true},
		"a package whose id starts alike": {GraphSchema{Nodes: []*NodeSchema{{ID: "a", Function: "acme/erp-2/find"}, {ID: "b", Function: "acme/erp/old/find"}}}, false},
		"an allowed tool":                 {agentWith("allowedTools", []any{"fuse/pkg/logic/sum", "acme/erp/find"}), true},
		"a tool with bound inputs":        {agentWith("toolBindings", []any{map[string]any{"function": "acme/erp/find"}}), true},
		"tools of other packages":         {agentWith("allowedTools", []any{"fuse/pkg/logic/sum"}), false},
		"its name in another input":       {agentWith("prompt", []any{"acme/erp/find"}), false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.schema.UsesPackage("acme/erp"))
		})
	}
}
