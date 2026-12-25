package packages

import (
	"context"

	"github.com/open-source-cloud/fuse/internal/agents"
	"github.com/open-source-cloud/fuse/internal/packages/functions/ai"
	"github.com/open-source-cloud/fuse/internal/packages/functions/mcp"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// agentMCPClient gives ai/agent the mcp package's client (issue #157), so server tools run with
// the same timeouts and size limits as mcp/call.
type agentMCPClient struct{}

var _ ai.MCPClient = agentMCPClient{}

func (agentMCPClient) ListTools(ctx context.Context, conn ai.MCPServerConnection) ([]ai.MCPTool, error) {
	tools, err := mcp.ListServerTools(ctx, mcp.Server{URL: conn.URL, Token: conn.Token, Timeout: conn.Timeout})
	if err != nil {
		return nil, err
	}
	out := make([]ai.MCPTool, 0, len(tools))
	for _, t := range tools {
		out = append(out, ai.MCPTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema, Repeatable: t.Repeatable})
	}
	return out, nil
}

func (agentMCPClient) CallTool(ctx context.Context, conn ai.MCPServerConnection, tool string, args map[string]any) (map[string]any, error) {
	return mcp.CallServerTool(ctx, mcp.Server{URL: conn.URL, Token: conn.Token, Timeout: conn.Timeout}, tool, args)
}

// storeRefResolver resolves {{secret:NAME}} and {{credential:ID.FIELD}} references against the
// secret store, scoped to the workflow environment (ADR-0031).
type storeRefResolver struct {
	store secrets.SecretStore
}

var _ ai.RefResolver = storeRefResolver{}

func (r storeRefResolver) ResolveRefs(ctx context.Context, environment, s string) (string, error) {
	reveal := func(name string) (string, error) {
		v, err := r.store.Resolve(ctx, secrets.Scope{Environment: environment}, name)
		if err != nil {
			return "", err
		}
		return v.Reveal(), nil
	}
	out, err := secrets.ReplaceSecretRefs(s, reveal)
	if err != nil {
		return "", err
	}
	return secrets.ReplaceCredentialRefs(out, reveal)
}

// agentOptions builds the ai package options from the engine services.
func agentOptions(store secrets.SecretStore, runs agents.Store, live *agents.Live) ai.Options {
	if store == nil {
		return ai.Options{Agents: runs, Live: live}
	}
	return ai.Options{Agents: runs, Live: live, Refs: storeRefResolver{store: store}, MCP: agentMCPClient{}}
}
