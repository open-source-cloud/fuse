package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func sqlSchema(m InputMapping) *GraphSchema {
	return &GraphSchema{
		ID:    "s",
		Nodes: []*NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "q", Function: "fuse/pkg/sql/query"}},
		Edges: []*EdgeSchema{{ID: "e1", From: "start", To: "q", Input: []InputMapping{
			{Source: SourceCredential, Variable: "erp.dsn", MapTo: "dsn"},
			{Source: SourceFlow, Variable: "start.id", MapTo: "args"},
			m,
		}}},
	}
}

func TestGraphSchema_CheckStaticInputs(t *testing.T) {
	tests := []struct {
		name string
		m    InputMapping
		ok   bool
	}{
		{"static sql with parameters", InputMapping{Source: SourceSchema, Value: "SELECT * FROM orders WHERE id = $1", MapTo: "sql"}, true},
		{"sql from the flow", InputMapping{Source: SourceFlow, Variable: "trigger.query", MapTo: "sql"}, false},
		{"sql from a secret", InputMapping{Source: SourceSecret, Variable: "q", MapTo: "sql"}, false},
		{"sql from a credential", InputMapping{Source: SourceCredential, Variable: "x.q", MapTo: "sql"}, false},
		{"reference inside the text", InputMapping{Source: SourceSchema, Value: "SELECT * FROM {{secret:TABLE}}", MapTo: "sql"}, false},
		{"not a string", InputMapping{Source: SourceSchema, Value: []any{"SELECT 1"}, MapTo: "sql"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sqlSchema(tt.m).CheckStaticInputs()
			if tt.ok {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrSQLTextNotStatic)
			}
		})
	}
}

func TestGraphSchema_CheckStaticInputs_OtherNodesUntouched(t *testing.T) {
	s := &GraphSchema{
		Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "b", Function: "fuse/pkg/http/request"}},
		Edges: []*EdgeSchema{{ID: "e", From: "a", To: "b", Input: []InputMapping{{Source: SourceFlow, Variable: "a.x", MapTo: "sql"}}}},
	}
	assert.NoError(t, s.CheckStaticInputs())
}

func TestGraphSchema_CheckStaticInputs_AgentToolConfig(t *testing.T) {
	agent := func(m InputMapping) *GraphSchema {
		return &GraphSchema{
			Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "agent", Function: "fuse/pkg/ai/agent"}},
			Edges: []*EdgeSchema{{ID: "e", From: "a", To: "agent", Input: []InputMapping{m}}},
		}
	}
	assert.NoError(t, agent(InputMapping{Source: SourceSchema, MapTo: "toolBindings", Value: []any{map[string]any{"function": "fuse/pkg/sql/query"}}}).CheckStaticInputs())
	assert.NoError(t, agent(InputMapping{Source: SourceFlow, Variable: "a.question", MapTo: "input"}).CheckStaticInputs())
	assert.ErrorIs(t, agent(InputMapping{Source: SourceFlow, Variable: "trigger.bindings", MapTo: "toolBindings"}).CheckStaticInputs(), ErrAgentToolConfigNotStatic)
	assert.ErrorIs(t, agent(InputMapping{Source: SourceFlow, Variable: "trigger.servers", MapTo: "mcpServers"}).CheckStaticInputs(), ErrAgentToolConfigNotStatic)
}
