package cli

import (
	"cmp"
	"context"
	_ "embed" // the skill
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// mcpConnectTimeout is how long the engine has to open an MCP session.
const mcpConnectTimeout = 20 * time.Second

// agentSkill teaches an AI agent to work with Fuse.
//
//go:embed skill/SKILL.md
var agentSkill string

func newMCPCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Connect Claude Code and other AI agents to an engine",
		Long: "Gives an AI agent the MCP tools of an engine and a guide on how to use them. The agent starts " +
			"\"fuse mcp serve\", which takes the address and the API key from your saved servers, so the key is never " +
			"written in the settings of the agent.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newMCPInstallCommand(), newMCPServeCommand(), newMCPConfigCommand(), newMCPSkillCommand())
	return cmd
}

func newMCPServeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "serve [server]",
		Short: "Pass the MCP tools of an engine to the agent that starts this",
		Long: "Speaks MCP on the standard input and output, and passes every call to the engine with the saved key. " +
			"An AI agent starts it: you do not need to run it yourself.",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeServers,
		RunE: func(cmd *cobra.Command, args []string) error {
			quietLog(cmd)
			t, err := resolveTarget(firstArg(args))
			if err != nil {
				return err
			}
			return serveMCP(cmd.Context(), t, &mcp.StdioTransport{})
		},
	}
}

func newMCPSkillCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "skill",
		Short: "Print the guide that teaches an AI agent to use Fuse",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := io.WriteString(cmd.OutOrStdout(), agentSkill)
			return err
		},
	}
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// serveMCP offers the tools of the engine on the transport until the agent leaves.
func serveMCP(ctx context.Context, t target, transport mcp.Transport) error {
	engine := &mcpEngine{target: t}
	defer engine.close()
	session, err := engine.session(ctx)
	if err != nil {
		return err
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fuse", Title: "Fuse", Version: engineVersion(session)}, &mcp.ServerOptions{
		Instructions: fmt.Sprintf("This is the engine %s.\n\n%s", t, session.InitializeResult().Instructions),
	})
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("read the tools of %s: %w", t, err)
		}
		server.AddTool(tool, engine.call)
	}
	if err := server.Run(ctx, transport); err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil {
		return err
	}
	return nil
}

func engineVersion(session *mcp.ClientSession) string {
	if info := session.InitializeResult().ServerInfo; info != nil {
		return cmp.Or(info.Version, "unknown")
	}
	return "unknown"
}

// mcpEngine is the MCP session with the engine. It opens a new one after a lost connection, because the
// agent keeps this program running while the engine restarts.
type mcpEngine struct {
	target target

	mu      sync.Mutex
	current *mcp.ClientSession
}

func (e *mcpEngine) session(ctx context.Context) (*mcp.ClientSession, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil {
		return e.current, nil
	}
	ctx, cancel := context.WithTimeout(ctx, mcpConnectTimeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "fuse-cli", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             e.target.URL + "/mcp",
		HTTPClient:           &http.Client{Transport: keyTransport{key: e.target.Key, origin: e.target.URL}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		err = fmt.Errorf("no MCP at %s: %w", e.target, err)
		if unreachable := (*url.Error)(nil); !errors.As(err, &unreachable) { // explain says it for these
			err = fmt.Errorf("%w. To find out why: fuse doctor", err)
		}
		return nil, &exitError{code: exitServer, err: err}
	}
	e.current = session
	return session, nil
}

// call passes a tool call on. A lost call is not repeated, since the engine may have done it.
func (e *mcpEngine) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	session, err := e.session(ctx)
	if err != nil {
		return failedTool(err), nil
	}
	params := &mcp.CallToolParams{Name: req.Params.Name}
	if len(req.Params.Arguments) > 0 {
		params.Arguments = req.Params.Arguments
	}
	result, err := session.CallTool(ctx, params)
	var refused *jsonrpc.Error
	switch {
	case err == nil:
		return result, nil
	case errors.As(err, &refused), ctx.Err() != nil:
		return nil, err
	}
	e.drop(session)
	return failedTool(fmt.Errorf("the engine %s did not answer, so check if the call was done before you repeat it: %w", e.target, err)), nil
}

func failedTool(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
}

func (e *mcpEngine) drop(session *mcp.ClientSession) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current == session {
		e.current = nil
	}
	_ = session.Close()
}

func (e *mcpEngine) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil {
		_ = e.current.Close()
	}
}

// keyTransport adds the API key to the requests to the engine, and to no other address.
type keyTransport struct {
	key    string
	origin string
}

func (k keyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if origin, err := url.Parse(k.origin); k.key != "" && err == nil && req.URL.Host == origin.Host && req.URL.Scheme == origin.Scheme {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+k.key)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func newMCPConfigCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "config [server]",
		Short: "Print the settings for an agent that install does not know",
		Long: "Prints the JSON that most MCP clients take in their settings. It holds the path of this program and the " +
			"name of the server, and no key.",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeServers,
		RunE: func(cmd *cobra.Command, args []string) error {
			bridge, err := newMCPBridge(name, firstArg(args))
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"mcpServers": map[string]any{bridge.name: bridge.entry()}})
		},
	}
	addMCPNameFlag(cmd, &name)
	return cmd
}

func addMCPNameFlag(cmd *cobra.Command, name *string) {
	cmd.Flags().StringVar(name, "name", "fuse", "Name of the MCP server in the agent. Give each engine its own")
}

// mcpEntry is how the settings of an agent say which program to start.
type mcpEntry struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

func (e mcpEntry) json() string {
	raw, _ := json.Marshal(e) //nolint:errchkjson // two fields of text always encode
	return string(raw)
}
