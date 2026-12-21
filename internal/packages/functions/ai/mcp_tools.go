package ai

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/pkg/llm"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// MCP servers on an agent (issue #157). The node config names each server by a credential
// (ADR-0031) whose url and token fields the engine resolves; the model only sees the server's
// tools, namespaced as mcp__<server>__<tool>, and never the url or the token.

const (
	// mcpToolPrefix starts the name of every MCP tool offered to the model.
	mcpToolPrefix = "mcp" + toolNameSeparator
	// maxToolNameLen is the longest tool name providers accept (OpenAI and Anthropic: 64).
	maxToolNameLen = 64
	// maxMCPServers caps the servers one agent node may name.
	maxMCPServers = 8
	// maxMCPToolsPerServer caps the tools offered from one server; list the ones needed in
	// "tools" when a server has more.
	maxMCPToolsPerServer = 64
	// defaultMCPTimeout and maxMCPTimeout bound each list or call, in seconds.
	defaultMCPTimeout = 30
	maxMCPTimeout     = 300
	// maxMCPDescriptionLen cuts long tool descriptions, which count against the model context.
	maxMCPDescriptionLen = 1024
	// credentialFieldURL and credentialFieldToken are the credential fields an MCP server uses.
	credentialFieldURL   = "url"
	credentialFieldToken = "token"
)

var (
	mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	credentialIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)
	unsafeToolNameChars  = regexp.MustCompile(`[^A-Za-z0-9_-]`)

	// ErrMCPNotConfigured is returned when a node names MCP servers but the engine has no MCP
	// client or credential resolver.
	ErrMCPNotConfigured = errors.New("ai/agent: MCP servers are not available in this engine")
)

// MCPServerConnection is how the engine reaches one MCP server.
type MCPServerConnection struct {
	URL     string
	Token   string
	Timeout time.Duration
}

// MCPTool is one tool a server offers.
type MCPTool struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// MCPClient lists and calls the tools of an MCP server. The engine implements it with the same
// client as mcp/call, so timeouts and size limits match.
type MCPClient interface {
	ListTools(ctx context.Context, conn MCPServerConnection) ([]MCPTool, error)
	// CallTool returns the tool output. A tool that reports an error returns an error.
	CallTool(ctx context.Context, conn MCPServerConnection, tool string, args map[string]any) (map[string]any, error)
}

// RefResolver resolves {{secret:NAME}} and {{credential:ID.FIELD}} references in s for a workflow
// environment (ADR-0031). The ai package uses it for agent tool config the schema author wrote;
// it never resolves references in arguments the model writes.
type RefResolver interface {
	ResolveRefs(ctx context.Context, environment, s string) (string, error)
}

// mcpServerConfig is one entry of the agent's mcpServers input.
type mcpServerConfig struct {
	Name       string
	Credential string
	Tools      []string
	Timeout    time.Duration
}

// mcpToolTarget is what a mangled MCP tool name calls.
type mcpToolTarget struct {
	server string
	tool   string
	conn   MCPServerConnection
}

// parseMCPServers reads and validates the mcpServers input.
func parseMCPServers(input *workflow.FunctionInput) ([]mcpServerConfig, error) {
	raw := input.GetAnySliceOrDefault("mcpServers", nil)
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxMCPServers {
		return nil, fmt.Errorf("mcpServers: at most %d servers", maxMCPServers)
	}
	out := make([]mcpServerConfig, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("mcpServers[%d]: must be an object", i)
		}
		cfg, err := parseMCPServer(m)
		if err != nil {
			return nil, fmt.Errorf("mcpServers[%d]: %w", i, err)
		}
		if _, dup := seen[cfg.Name]; dup {
			return nil, fmt.Errorf("mcpServers[%d]: duplicate name %q", i, cfg.Name)
		}
		seen[cfg.Name] = struct{}{}
		out = append(out, cfg)
	}
	return out, nil
}

func parseMCPServer(m map[string]any) (mcpServerConfig, error) {
	name, _ := m["name"].(string)
	if !mcpServerNamePattern.MatchString(name) {
		return mcpServerConfig{}, errors.New("name must be 1 to 32 letters, digits, '_' or '-'")
	}
	credential, _ := m["credential"].(string)
	if !credentialIDPattern.MatchString(credential) {
		return mcpServerConfig{}, errors.New("credential must be the id of a credential with url and token fields")
	}
	cfg := mcpServerConfig{Name: name, Credential: credential, Timeout: defaultMCPTimeout * time.Second}
	if rawTools, ok := m["tools"]; ok && rawTools != nil {
		list, ok := rawTools.([]any)
		if !ok {
			return mcpServerConfig{}, errors.New("tools must be a list of tool names")
		}
		for _, t := range list {
			s, ok := t.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return mcpServerConfig{}, errors.New("tools must be a list of tool names")
			}
			cfg.Tools = append(cfg.Tools, s)
		}
	}
	if rawTimeout, ok := m["timeout"]; ok && rawTimeout != nil {
		secs, ok := toInt(rawTimeout)
		if !ok || secs <= 0 || secs > maxMCPTimeout {
			return mcpServerConfig{}, fmt.Errorf("timeout must be 1 to %d seconds", maxMCPTimeout)
		}
		cfg.Timeout = time.Duration(secs) * time.Second
	}
	return cfg, nil
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

// mcpToolName is the name the model sees for a server tool, or "" when it cannot be made safe.
func mcpToolName(server, tool string) string {
	name := mcpToolPrefix + server + toolNameSeparator + unsafeToolNameChars.ReplaceAllString(tool, "_")
	if len(name) > maxToolNameLen {
		return ""
	}
	return name
}

// loadMCPTools connects to each configured server, lists its tools and returns the tools to offer
// the model with their targets. A server that cannot be reached, or an allowlisted tool the
// server does not offer, fails the run: a silently missing tool would only confuse the model.
func (e *agentExecutor) loadMCPTools(ctx context.Context) error {
	if len(e.mcpServers) == 0 {
		return nil
	}
	if e.mcp == nil || e.refs == nil {
		return ErrMCPNotConfigured
	}
	e.mcpTargets = make(map[string]mcpToolTarget)
	for _, srv := range e.mcpServers {
		conn, err := e.mcpConnection(ctx, srv)
		if err != nil {
			return err
		}
		listCtx, cancel := context.WithTimeout(ctx, srv.Timeout)
		tools, err := e.mcp.ListTools(listCtx, conn)
		cancel()
		if err != nil {
			return fmt.Errorf("MCP server %q: list tools: %s", srv.Name, scrub(err.Error(), conn))
		}
		if err := e.addMCPTools(srv, conn, tools); err != nil {
			return err
		}
	}
	return nil
}

func (e *agentExecutor) mcpConnection(ctx context.Context, srv mcpServerConfig) (MCPServerConnection, error) {
	url, err := e.refs.ResolveRefs(ctx, e.environment, secrets.CredentialRefToken(srv.Credential, credentialFieldURL))
	if err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
		return MCPServerConnection{}, fmt.Errorf("MCP server %q: resolve credential %q: %w", srv.Name, srv.Credential, err)
	}
	if strings.TrimSpace(url) == "" {
		return MCPServerConnection{}, fmt.Errorf("MCP server %q: credential %q has no %s field", srv.Name, srv.Credential, credentialFieldURL)
	}
	// The token is optional: a server may need no auth.
	token, err := e.refs.ResolveRefs(ctx, e.environment, secrets.CredentialRefToken(srv.Credential, credentialFieldToken))
	if err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
		return MCPServerConnection{}, fmt.Errorf("MCP server %q: resolve credential %q: %w", srv.Name, srv.Credential, err)
	}
	return MCPServerConnection{URL: url, Token: token, Timeout: srv.Timeout}, nil
}

func (e *agentExecutor) addMCPTools(srv mcpServerConfig, conn MCPServerConnection, tools []MCPTool) error {
	offered := make(map[string]MCPTool, len(tools))
	for _, t := range tools {
		offered[t.Name] = t
	}
	selected := tools
	if len(srv.Tools) > 0 {
		selected = make([]MCPTool, 0, len(srv.Tools))
		for _, name := range srv.Tools {
			t, ok := offered[name]
			if !ok {
				return fmt.Errorf("MCP server %q does not offer tool %q", srv.Name, name)
			}
			selected = append(selected, t)
		}
	}
	if len(selected) > maxMCPToolsPerServer {
		return fmt.Errorf("MCP server %q offers %d tools, over the %d limit; list the ones the agent needs in tools", srv.Name, len(selected), maxMCPToolsPerServer)
	}
	for _, t := range selected {
		name := mcpToolName(srv.Name, t.Name)
		if name == "" {
			return fmt.Errorf("MCP server %q: tool %q makes a name longer than %d characters; use a shorter server name", srv.Name, t.Name, maxToolNameLen)
		}
		if _, taken := e.byMangled[name]; taken {
			return fmt.Errorf("MCP server %q: tool name %q is already used", srv.Name, name)
		}
		if _, taken := e.mcpTargets[name]; taken {
			return fmt.Errorf("MCP server %q: tools %q collide once made safe for the model", srv.Name, name)
		}
		e.mcpTargets[name] = mcpToolTarget{server: srv.Name, tool: t.Name, conn: conn}
		e.llmTools = append(e.llmTools, llm.Tool{
			Name:        name,
			Description: mcpToolDescription(srv.Name, t),
			Parameters:  objectSchema(t.InputSchema),
		})
	}
	return nil
}

func mcpToolDescription(server string, t MCPTool) string {
	desc := strings.TrimSpace(t.Description)
	if len(desc) > maxMCPDescriptionLen {
		desc = desc[:maxMCPDescriptionLen]
	}
	if desc == "" {
		return fmt.Sprintf("Tool %s of the %s MCP server", t.Name, server)
	}
	return fmt.Sprintf("[%s MCP server] %s", server, desc)
}

// objectSchema makes sure a tool schema is a JSON Schema object, as providers require.
func objectSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{"type": jsonTypeObject, "properties": map[string]any{}}
	}
	if t, _ := schema["type"].(string); t != jsonTypeObject {
		out := make(map[string]any, len(schema)+1)
		for k, v := range schema {
			out[k] = v
		}
		out["type"] = jsonTypeObject
		return out
	}
	return schema
}

// executeMCPToolCall calls a server tool for the model. Errors go back to the model as the tool
// result, with the server url and token removed.
func (e *agentExecutor) executeMCPToolCall(ctx context.Context, tc llm.ToolCall, target mcpToolTarget, args map[string]any) (llm.Message, map[string]any) {
	id := "mcp:" + target.server + "/" + target.tool
	callCtx, cancel := context.WithTimeout(ctx, target.conn.Timeout)
	defer cancel()
	out, err := e.mcp.CallTool(callCtx, target.conn, target.tool, args)
	if err != nil {
		msg := scrub(err.Error(), target.conn)
		if out != nil {
			if text, _ := out["text"].(string); text != "" {
				msg = "tool returned an error: " + scrub(text, target.conn)
			}
		}
		return e.toolError(tc, id, args, msg)
	}
	step := map[string]any{"tool": id, "arguments": args, "result": out}
	return toolMessage(tc, out), step
}

// scrub removes the server url and token from text that may reach the model or the logs.
func scrub(s string, conn MCPServerConnection) string {
	for _, secret := range []string{conn.Token, conn.URL} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}
