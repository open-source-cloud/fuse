package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRefs resolves {{credential:ID.FIELD}} tokens from a map keyed "ID.FIELD".
type fakeRefs map[string]string

func (f fakeRefs) ResolveRefs(_ context.Context, _ string, s string) (string, error) {
	return secrets.ReplaceCredentialRefs(s, func(name string) (string, error) {
		key := strings.Replace(strings.TrimPrefix(name, "cred/"), "/", ".", 1)
		v, ok := f[key]
		if !ok {
			return "", fmt.Errorf("%s: %w", name, secrets.ErrSecretNotFound)
		}
		return v, nil
	})
}

type mcpCall struct {
	conn MCPServerConnection
	tool string
	args map[string]any
}

type fakeMCP struct {
	tools   map[string][]MCPTool // by url
	listErr error
	callErr error
	calls   []mcpCall
}

func (f *fakeMCP) ListTools(_ context.Context, conn MCPServerConnection) ([]MCPTool, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.tools[conn.URL], nil
}

func (f *fakeMCP) CallTool(_ context.Context, conn MCPServerConnection, tool string, args map[string]any) (map[string]any, error) {
	f.calls = append(f.calls, mcpCall{conn: conn, tool: tool, args: args})
	if f.callErr != nil {
		return map[string]any{"isError": true}, f.callErr
	}
	return map[string]any{"text": "42 issues", "isError": false}, nil
}

var githubTools = []MCPTool{
	{Name: "search_issues", Description: "Search issues", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}},
	{Name: "delete_repo", Description: "Delete a repository"},
}

func githubSetup() (*fakeMCP, fakeRefs) {
	mcp := &fakeMCP{tools: map[string][]MCPTool{"https://mcp.example.com/mcp": githubTools}}
	refs := fakeRefs{"gh.url": "https://mcp.example.com/mcp", "gh.token": "tok-123"}
	return mcp, refs
}

func TestAgent_MCPServerToolsAreOfferedAndCalled(t *testing.T) {
	mcp, refs := githubSetup()
	prov := &fakeModel{replies: []reply{
		toolCallResponse("c1", "mcp__github__search_issues", `{"q":"bug"}`),
		finalAnswer("there are 42 issues"),
	}}

	_, out := runAgentWith(t, registryWith(prov), &fakeToolRegistry{}, Options{MCP: mcp, Refs: refs}, map[string]any{
		"input":      "how many bugs?",
		"mcpServers": []any{map[string]any{"name": "github", "credential": "gh", "tools": []any{"search_issues"}}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "there are 42 issues", out.Data["output"])
	assert.Equal(t, []string{"mcp__github__search_issues"}, prov.requests[0].toolNames(), "only allowlisted tools are offered")
	assert.Equal(t, "object", prov.requests[0].parameters(0)["type"])
	assert.Contains(t, prov.requests[0].tools[0].Description, "github MCP server")

	require.Len(t, mcp.calls, 1)
	assert.Equal(t, "search_issues", mcp.calls[0].tool)
	assert.Equal(t, map[string]any{"q": "bug"}, mcp.calls[0].args)
	assert.Equal(t, "tok-123", mcp.calls[0].conn.Token, "the token comes from the credential")

	for _, req := range prov.requests {
		assert.NotContains(t, req.text(t), "tok-123", "the model never sees the token")
	}
	steps := out.Data["steps"].([]map[string]any)
	assert.Equal(t, "mcp:github/search_issues", steps[0]["tool"])
}

func TestAgent_MCPServerWithoutAllowlistOffersAllTools(t *testing.T) {
	mcp, refs := githubSetup()
	prov := &fakeModel{replies: []reply{finalAnswer("ok")}}

	_, out := runAgentWith(t, registryWith(prov), &fakeToolRegistry{descriptors: []ToolDescriptor{sumDescriptor}}, Options{MCP: mcp, Refs: refs}, map[string]any{
		"input":      "hi",
		"mcpServers": []any{map[string]any{"name": "github", "credential": "gh"}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	assert.ElementsMatch(t, []string{"fuse__pkg__logic__sum", "mcp__github__search_issues", "mcp__github__delete_repo"}, prov.requests[0].toolNames())
	assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}}, prov.requests[0].parameters(2), "a tool without a schema gets an empty object schema")
}

func TestAgent_MCPToolErrorsGoBackToTheModelWithoutSecrets(t *testing.T) {
	mcp, refs := githubSetup()
	mcp.callErr = errors.New(`Post "https://mcp.example.com/mcp": bearer tok-123 rejected`)
	prov := &fakeModel{replies: []reply{
		toolCallResponse("c1", "mcp__github__search_issues", `{}`),
		finalAnswer("could not search"),
	}}

	_, out := runAgentWith(t, registryWith(prov), &fakeToolRegistry{}, Options{MCP: mcp, Refs: refs}, map[string]any{
		"input":      "search",
		"mcpServers": []any{map[string]any{"name": "github", "credential": "gh"}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status)
	result := prov.requests[1].text(t)
	assert.Contains(t, result, "[redacted]")
	assert.NotContains(t, result, "tok-123")
	assert.NotContains(t, result, "mcp.example.com")
}

func TestAgent_MCPConfigErrors(t *testing.T) {
	tests := []struct {
		name    string
		servers []any
		opts    func(*fakeMCP, fakeRefs) Options
		want    string
	}{
		{name: "bad name", servers: []any{map[string]any{"name": "git hub", "credential": "gh"}}, want: "name must be"},
		{name: "no credential", servers: []any{map[string]any{"name": "github"}}, want: "credential must be"},
		{name: "duplicate", servers: []any{map[string]any{"name": "a", "credential": "gh"}, map[string]any{"name": "a", "credential": "gh"}}, want: "duplicate name"},
		{name: "timeout", servers: []any{map[string]any{"name": "a", "credential": "gh", "timeout": 999}}, want: "timeout must be"},
		{name: "unknown tool", servers: []any{map[string]any{"name": "github", "credential": "gh", "tools": []any{"nope"}}}, want: `does not offer tool "nope"`},
		{name: "credential without url", servers: []any{map[string]any{"name": "github", "credential": "other"}}, want: "has no url field"},
		{name: "not wired", servers: []any{map[string]any{"name": "github", "credential": "gh"}}, opts: func(*fakeMCP, fakeRefs) Options { return Options{} }, want: "not available"},
		{name: "name too long", servers: []any{map[string]any{"name": "github", "credential": "gh"}}, opts: func(_ *fakeMCP, refs fakeRefs) Options {
			long := &fakeMCP{tools: map[string][]MCPTool{"https://mcp.example.com/mcp": {{Name: strings.Repeat("t", 60)}}}}
			return Options{MCP: long, Refs: refs}
		}, want: "longer than 64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mcp, refs := githubSetup()
			opts := Options{MCP: mcp, Refs: refs}
			if tt.opts != nil {
				opts = tt.opts(mcp, refs)
			}
			prov := &fakeModel{replies: []reply{finalAnswer("ok")}}

			_, out := runAgentWith(t, registryWith(prov), &fakeToolRegistry{}, opts, map[string]any{"input": "x", "mcpServers": tt.servers})

			msg := fmt.Sprint(out.Data["error"])
			assert.Contains(t, msg, tt.want)
			assert.Empty(t, prov.requests, "the model is not called with a broken config")
		})
	}
}

func TestAgent_MCPListErrorIsScrubbed(t *testing.T) {
	mcp, refs := githubSetup()
	mcp.listErr = errors.New("connect https://mcp.example.com/mcp failed")
	prov := &fakeModel{}

	_, out := runAgentWith(t, registryWith(prov), &fakeToolRegistry{}, Options{MCP: mcp, Refs: refs}, map[string]any{
		"input":      "x",
		"mcpServers": []any{map[string]any{"name": "github", "credential": "gh"}},
	})

	assert.Equal(t, workflow.FunctionError, out.Status)
	assert.NotContains(t, fmt.Sprint(out.Data["error"]), "mcp.example.com")
}
