package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/spf13/cobra"
	"github.com/tidwall/sjson"
)

// agentClaude is Claude Code, which differs from the others in a few places.
const agentClaude = "claude"

// mcpAgents are the agents install knows.
var mcpAgents = []string{agentClaude, "codex", "gemini", "cursor"}

// mcpNamePattern is what every agent takes as the name of an MCP server. It cannot look like an option.
var mcpNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// mcpBridge is the "fuse mcp serve" an agent starts.
type mcpBridge struct {
	name    string
	program string
	server  cliconfig.Server
}

func (b mcpBridge) args() []string { return []string{"mcp", "serve", b.server.Name} }

func (b mcpBridge) entry() mcpEntry { return mcpEntry{Command: b.program, Args: b.args()} }

// newMCPBridge names the server in the settings, so a later "fuse servers use" does not move an agent to
// another engine.
func newMCPBridge(name, flag string) (mcpBridge, error) {
	if !mcpNamePattern.MatchString(name) {
		return mcpBridge{}, usageError(fmt.Errorf("the name %q may have letters, digits, - and _", name))
	}
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return mcpBridge{}, err
	}
	cfg, err := store.Load()
	if err != nil {
		return mcpBridge{}, err
	}
	server, err := resolveServer(cfg, flag)
	if err != nil {
		return mcpBridge{}, err
	}
	if server.Name == "" {
		return mcpBridge{}, usageError(fmt.Errorf("%s is not saved, and the agent needs a saved server. Save it with: fuse servers add <name> %s", server.URL, server.URL))
	}
	program, err := os.Executable()
	if err != nil {
		return mcpBridge{}, err
	}
	return mcpBridge{name: name, program: program, server: server}, nil
}

type mcpInstallFlags struct {
	server  string
	name    string
	yes     bool
	noSkill bool
}

func newMCPInstallCommand() *cobra.Command {
	var flags mcpInstallFlags
	cmd := &cobra.Command{
		Use:   "install <" + strings.Join(mcpAgents, "|") + ">",
		Short: "Connect an AI agent to an engine and teach it Fuse",
		Long: "Adds the engine as an MCP server to the settings of the agent, for your user, and saves a guide on Fuse " +
			"where the agent looks for skills. It first shows what will change and asks you. Without a terminal it needs " +
			"--yes, and without it changes nothing.",
		Example:   "  fuse mcp install claude\n  fuse mcp install codex --server production --name fuse-production",
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		ValidArgs: mcpAgents,
		RunE:      func(cmd *cobra.Command, args []string) error { return installMCP(cmd, args[0], flags) },
	}
	addServerFlag(cmd, &flags.server)
	addMCPNameFlag(cmd, &flags.name)
	cmd.Flags().BoolVarP(&flags.yes, "yes", "y", false, "Make the changes without asking")
	cmd.Flags().BoolVar(&flags.noSkill, "no-skill", false, "Do not save the guide")
	return cmd
}

// agentChange is one change to the settings of an agent: what a person sees, and what does it.
type agentChange struct {
	text  string
	apply func(ctx context.Context) error
}

func installMCP(cmd *cobra.Command, agent string, flags mcpInstallFlags) error {
	bridge, err := newMCPBridge(flags.name, flags.server)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	changes, err := planAgent(agent, home, bridge)
	if err != nil {
		return err
	}
	if !flags.noSkill {
		skill, err := planSkill(skillPath(agent, home))
		if err != nil {
			return err
		}
		changes = append(changes, skill...)
	}
	out := cmd.OutOrStdout()
	say(out, "Server: %s", target{Name: bridge.server.Name, URL: bridge.server.URL})
	if bridge.server.KeyIn == "" && os.Getenv(apiKeyEnv) != "" {
		say(cmd.ErrOrStderr(), "%s this server has no saved key, and the agent may not see %s. Save the key with: fuse servers add %s %s",
			yellow("Warning:"), apiKeyEnv, bridge.server.Name, bridge.server.URL)
	}
	if len(changes) == 0 {
		say(out, "Nothing to change: %s already has it.", agent)
		return nil
	}
	say(out, "This will:")
	for _, c := range changes {
		say(out, "  - %s", c.text)
	}
	if err := agree(cmd, flags.yes); err != nil {
		return err
	}
	for _, c := range changes {
		if err := c.apply(cmd.Context()); err != nil {
			return err
		}
	}
	say(out, "Done. Start %s again and ask it, for example: which workflows do we have in Fuse?", agent)
	return nil
}

// agree asks before a change to the files of another program.
func agree(cmd *cobra.Command, yes bool) error {
	if yes {
		return nil
	}
	if !interactive() {
		return usageError(errors.New("nothing was changed. To make these changes, add --yes"))
	}
	_, _ = fmt.Fprint(cmd.ErrOrStderr(), "Go on? [y/N] ")
	answer, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !slices.Contains([]string{"y", "yes"}, strings.ToLower(strings.TrimSpace(answer))) {
		return errors.New("nothing was changed")
	}
	return nil
}

func planAgent(agent, home string, bridge mcpBridge) ([]agentChange, error) {
	start := append([]string{bridge.program}, bridge.args()...)
	switch agent {
	case agentClaude:
		return planClaude(home, bridge, start)
	case "codex": // replaces one with the same name
		return planCommands(agent, append([]string{"codex", "mcp", "add", bridge.name, "--"}, start...))
	case "gemini": // the same
		return planCommands(agent, append([]string{"gemini", "mcp", "add", "--scope", "user", bridge.name}, start...))
	default:
		return planCursor(filepath.Join(home, ".cursor", "mcp.json"), bridge)
	}
}

// planClaude removes one with the same name first, because "claude mcp add" does not replace it.
func planClaude(home string, bridge mcpBridge, start []string) ([]agentChange, error) {
	settings := filepath.Join(cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), home), ".claude.json")
	saved, _, err := savedMCPEntry(settings, bridge.name)
	if err != nil {
		return nil, err
	}
	if saved != nil && saved.json() == bridge.entry().json() {
		return nil, nil
	}
	var commands [][]string
	if saved != nil {
		commands = append(commands, []string{agentClaude, "mcp", "remove", "--scope", "user", bridge.name})
	}
	commands = append(commands, append([]string{agentClaude, "mcp", "add", "--scope", "user", bridge.name, "--"}, start...))
	return planCommands(agentClaude, commands...)
}

// planCommands runs the own command of the agent, which knows the format of its settings.
func planCommands(agent string, commands ...[]string) ([]agentChange, error) {
	program, err := exec.LookPath(agent)
	if err != nil {
		return nil, fmt.Errorf("the command %s is not on this computer, or not in the PATH. To set it up by hand: fuse mcp config", agent)
	}
	changes := make([]agentChange, 0, len(commands))
	for _, args := range commands {
		text := "run: " + strings.Join(args, " ")
		if agent != agentClaude {
			text += " (it replaces one with the same name)"
		}
		changes = append(changes, agentChange{
			text: text,
			apply: func(ctx context.Context) error {
				output, err := exec.CommandContext(ctx, program, args[1:]...).CombinedOutput() //nolint:gosec // G204: the commands above, which the person agreed to
				if err != nil {
					return fmt.Errorf("%s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
				}
				return nil
			},
		})
	}
	return changes, nil
}

// planCursor changes the file, since Cursor has no command for it. The rest of the file stays as it is.
func planCursor(path string, bridge mcpBridge) ([]agentChange, error) {
	saved, raw, err := savedMCPEntry(path, bridge.name)
	if err != nil {
		return nil, err
	}
	if saved != nil && saved.json() == bridge.entry().json() {
		return nil, nil
	}
	if len(raw) == 0 {
		raw = []byte("{\n  \"mcpServers\": {}\n}\n")
	}
	changed, err := sjson.SetBytesOptions(raw, "mcpServers."+bridge.name, bridge.entry(), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	verb := "add"
	if saved != nil {
		verb = "replace"
	}
	return []agentChange{{
		text:  fmt.Sprintf("%s mcpServers.%s in %s: %s", verb, bridge.name, path, bridge.entry().json()),
		apply: func(context.Context) error { return writeAgentFile(path, changed) },
	}}, nil
}

// savedMCPEntry reads the MCP server an agent has under the name, and the whole file.
func savedMCPEntry(path, name string) (*mcpEntry, []byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the settings of the agent
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(strings.TrimSpace(string(raw))) == 0) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var settings struct {
		Servers map[string]mcpEntry `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, nil, fmt.Errorf("%s is not plain JSON, so it was left alone: %w. To set it up by hand: fuse mcp config", path, err)
	}
	if entry, ok := settings.Servers[name]; ok {
		return &entry, raw, nil
	}
	return nil, raw, nil
}

// skillPath is where the agent looks for the skills of the user. The others share one folder.
func skillPath(agent, home string) string {
	folder := filepath.Join(home, ".agents")
	if agent == agentClaude {
		folder = cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
	}
	return filepath.Join(folder, "skills", "fuse", "SKILL.md")
}

func planSkill(path string) ([]agentChange, error) {
	saved, err := os.ReadFile(path) //nolint:gosec // G304: the skill this command writes
	text := "save the guide in " + path + " (read it with: fuse mcp skill)"
	switch {
	case err == nil && string(saved) == agentSkill:
		return nil, nil
	case err == nil:
		text = "replace the guide in " + path + ", which is different (read the new one with: fuse mcp skill)"
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	return []agentChange{{text: text, apply: func(context.Context) error { return writeAgentFile(path, []byte(agentSkill)) }}}, nil
}

// writeAgentFile writes in place, so a link to a file kept somewhere else stays a link.
func writeAgentFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o600)
}
