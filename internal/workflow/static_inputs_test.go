package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func sqlSchema(function string, m InputMapping) *GraphSchema {
	return &GraphSchema{
		ID:    "s",
		Nodes: []*NodeSchema{{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "q", Function: function}},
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
		{"table in the schema", InputMapping{Source: SourceSchema, Value: "orders", MapTo: "table"}, true},
		{"table from the flow", InputMapping{Source: SourceFlow, Variable: "trigger.table", MapTo: "table"}, false},
		{"not a string", InputMapping{Source: SourceSchema, Value: []any{"SELECT 1"}, MapTo: "sql"}, false},
	}
	for _, tt := range tests {
		for _, function := range []string{"fuse/pkg/sql/query", "fuse/pkg/sql/exec", "fuse/pkg/cloudflare/d1/query"} {
			want := ErrSQLTextNotStatic
			if tt.m.MapTo == "table" {
				if function == d1QueryFunctionID {
					continue // it has no table input
				}
				want = ErrSQLTableNotStatic
			}
			t.Run(tt.name+" in "+function, func(t *testing.T) {
				err := sqlSchema(function, tt.m).CheckStaticInputs()
				if tt.ok {
					assert.NoError(t, err)
				} else {
					assert.ErrorIs(t, err, want)
				}
			})
		}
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
	assert.ErrorIs(t, agent(InputMapping{Source: SourceFlow, Variable: "trigger.workflows", MapTo: "workflows"}).CheckStaticInputs(), ErrAgentToolConfigNotStatic)
}

func TestGraphSchema_CheckStaticInputs_SSHConnection(t *testing.T) {
	node := func(m InputMapping) *GraphSchema {
		return &GraphSchema{
			Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "s", Function: "fuse/pkg/sftp/get"}},
			Edges: []*EdgeSchema{{ID: "e", From: "a", To: "s", Input: []InputMapping{m}}},
		}
	}
	tests := []struct {
		name string
		m    InputMapping
		want error
	}{
		{"host in the schema", InputMapping{Source: SourceSchema, Value: "sftp.example.com", MapTo: "host"}, nil},
		{"host from a credential", InputMapping{Source: SourceCredential, Variable: "bank.host", MapTo: "host"}, nil},
		{"path from the flow", InputMapping{Source: SourceFlow, Variable: "a.path", MapTo: "path"}, nil},
		{"password from a credential", InputMapping{Source: SourceCredential, Variable: "bank.password", MapTo: "password"}, nil},
		{"key from a secret", InputMapping{Source: SourceSecret, Variable: "KEY", MapTo: "privateKey"}, nil},
		{"password reference", InputMapping{Source: SourceSchema, Value: "{{credential:bank.password}}", MapTo: "password"}, nil},
		{"host from the flow", InputMapping{Source: SourceFlow, Variable: "a.host", MapTo: "host"}, ErrSSHServerFromFlow},
		{"host key from the flow", InputMapping{Source: SourceFlow, Variable: "a.key", MapTo: "hostKey"}, ErrSSHServerFromFlow},
		{"password in the schema", InputMapping{Source: SourceSchema, Value: "hunter2", MapTo: "password"}, ErrSSHCredentialNotFromStore},
		{"key from the flow", InputMapping{Source: SourceFlow, Variable: "a.key", MapTo: "privateKey"}, ErrSSHCredentialNotFromStore},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := node(tt.m).CheckStaticInputs()
			if tt.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.want)
			assert.True(t, IsStaticInputError(err), "the API must answer 400 with the reason")
		})
	}
}

func TestGraphSchema_CheckStaticInputs_SSHCommand(t *testing.T) {
	node := func(m InputMapping) *GraphSchema {
		return &GraphSchema{
			Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "s", Function: "fuse/pkg/ssh/exec"}},
			Edges: []*EdgeSchema{{ID: "e", From: "a", To: "s", Input: []InputMapping{m}}},
		}
	}
	assert.NoError(t, node(InputMapping{Source: SourceSchema, Value: "systemctl restart", MapTo: "command"}).CheckStaticInputs())
	assert.NoError(t, node(InputMapping{Source: SourceFlow, Variable: "a.args", MapTo: "args"}).CheckStaticInputs())
	assert.ErrorIs(t, node(InputMapping{Source: SourceFlow, Variable: "a.command", MapTo: "command"}).CheckStaticInputs(), ErrSSHCommandNotStatic)
	assert.True(t, IsStaticInputError(ErrSSHCommandNotStatic))
	assert.ErrorIs(t, node(InputMapping{Source: SourceCredential, Variable: "x.command", MapTo: "command"}).CheckStaticInputs(), ErrSSHCommandNotStatic)
	assert.ErrorIs(t, node(InputMapping{Source: SourceSchema, Value: "echo {{secret:TOKEN}}", MapTo: "command"}).CheckStaticInputs(), ErrSSHCommandNotStatic)
	assert.ErrorIs(t, node(InputMapping{Source: SourceFlow, Variable: "a.host", MapTo: "host"}).CheckStaticInputs(), ErrSSHServerFromFlow)
}

func TestGraphSchema_CheckStaticInputs_A2AAgent(t *testing.T) {
	node := func(m InputMapping) *GraphSchema {
		return &GraphSchema{
			Nodes: []*NodeSchema{{ID: "a", Function: "fuse/pkg/debug/nil"}, {ID: "ask", Function: "fuse/pkg/a2a/send"}},
			Edges: []*EdgeSchema{{ID: "e", From: "a", To: "ask", Input: []InputMapping{m}}},
		}
	}
	assert.NoError(t, node(InputMapping{Source: SourceSchema, Value: "https://agent.example.com", MapTo: "url"}).CheckStaticInputs())
	assert.NoError(t, node(InputMapping{Source: SourceCredential, Variable: "agent.url", MapTo: "url"}).CheckStaticInputs())
	assert.NoError(t, node(InputMapping{Source: SourceFlow, Variable: "a.question", MapTo: "message"}).CheckStaticInputs())

	err := node(InputMapping{Source: SourceFlow, Variable: "a.agent", MapTo: "url"}).CheckStaticInputs()
	assert.ErrorIs(t, err, ErrA2AAgentFromFlow)
	assert.True(t, IsStaticInputError(err))
}
