package packages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type echoInput struct {
	Text string `json:"text"`
}

func newEchoMCPServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	server := sdk.NewServer(&sdk.Implementation{Name: "test"}, nil)
	sdk.AddTool(server, &sdk.Tool{Name: "echo", Description: "Echoes text"},
		func(_ context.Context, _ *sdk.CallToolRequest, in echoInput) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
		})
	sdk.AddTool(server, &sdk.Tool{Name: "look", Description: "Reads text", Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *sdk.CallToolRequest, in echoInput) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAgentOptions_ResolveCredentialAndCallServer(t *testing.T) {
	ctx := context.Background()
	srv := newEchoMCPServer(t, "tok")
	store := secrets.NewMemorySecretStore()
	scope := secrets.Scope{Environment: "prod"}
	require.NoError(t, store.Set(ctx, scope, secrets.CredentialSecretName("echo", "url"), srv.URL))
	require.NoError(t, store.Set(ctx, scope, secrets.CredentialSecretName("echo", "token"), "tok"))
	opts := agentOptions(InternalOptions{Secrets: store})

	url, err := opts.Refs.ResolveRefs(ctx, "prod", "{{credential:echo.url}}")
	require.NoError(t, err)
	token, err := opts.Refs.ResolveRefs(ctx, "prod", "{{credential:echo.token}}")
	require.NoError(t, err)
	_, err = opts.Refs.ResolveRefs(ctx, "dev", "{{credential:echo.token}}")
	require.ErrorIs(t, err, secrets.ErrSecretNotFound, "credentials are scoped to the environment")

	conn := ai.MCPServerConnection{URL: url, Token: token}
	tools, err := opts.MCP.ListTools(ctx, conn)
	require.NoError(t, err)
	require.Len(t, tools, 2)
	assert.Equal(t, "echo", tools[0].Name)
	assert.False(t, tools[0].Repeatable, "a tool that says nothing about itself may have effects")
	assert.True(t, tools[1].Repeatable, "a read only tool may run twice")

	out, err := opts.MCP.CallTool(ctx, conn, "echo", map[string]any{"text": "hi"})
	require.NoError(t, err)
	assert.Equal(t, "hi", out["text"])
}

func TestAgentOptions_NoStoreTurnsMCPOff(t *testing.T) {
	assert.Equal(t, ai.Options{}, agentOptions(InternalOptions{}))
}
