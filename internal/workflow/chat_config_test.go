package workflow

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGraphSchema_CheckChat(t *testing.T) {
	mapped := []*EdgeSchema{{ID: "e", From: "start", To: "agent", Input: []InputMapping{{MapTo: "conversation"}}}}
	tests := []struct {
		name  string
		chat  *ChatConfig
		edges []*EdgeSchema
		ok    bool
	}{
		{"no chat", nil, nil, true},
		{"switched off", &ChatConfig{}, nil, true},
		{"agent with a conversation", &ChatConfig{Enabled: true}, mapped, true},
		{"agent without a conversation", &ChatConfig{Enabled: true}, []*EdgeSchema{{ID: "e", From: "start", To: "agent"}}, false},
		{"conversation on another node", &ChatConfig{Enabled: true}, []*EdgeSchema{{ID: "e", From: "agent", To: "start", Input: mapped[0].Input}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema := &GraphSchema{Chat: tt.chat, Edges: tt.edges, Nodes: []*NodeSchema{
				{ID: "start", Function: "fuse/pkg/debug/nil"}, {ID: "agent", Function: agentFunctionID},
			}}

			err := schema.CheckChat()

			if tt.ok {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, ErrInvalidChat)
		})
	}
}
