package mcpserver_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewHandler_SchemaSwitchToolsCallTheAPI(t *testing.T) {
	const path = "/v1/schemas/daily"
	tests := []struct {
		name string
		tool string
		args map[string]any
		want apiCall
	}{
		{
			"disable", "disable_schema", map[string]any{"schemaId": "daily", "reason": "maintenance"},
			apiCall{method: http.MethodPost, path: path + "/disable", body: map[string]any{"reason": "maintenance"}},
		},
		{"enable", "enable_schema", map[string]any{"schemaId": "daily"}, apiCall{method: http.MethodPost, path: path + "/enable"}},
		{"delete", "delete_schema", map[string]any{"schemaId": "daily"}, apiCall{method: http.MethodDelete, path: path}},
		{
			"delete one that others start", "delete_schema", map[string]any{"schemaId": "daily", "force": true},
			apiCall{method: http.MethodDelete, path: path, query: "force=true"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			session := connect(t, api.handler())

			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tt.tool, Arguments: tt.args})

			require.NoError(t, err)
			require.False(t, res.IsError, textOf(t, res))
			tt.want.authz = testAuthz
			assert.Equal(t, tt.want, api.lastCall(t))
		})
	}
}
