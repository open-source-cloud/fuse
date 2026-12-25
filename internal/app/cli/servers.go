package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// serverCheckTimeout is how long a new server has to answer.
const serverCheckTimeout = 15 * time.Second

// maxKeyBytes limits what --key-stdin reads.
const maxKeyBytes = 4 << 10

func newServersCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "servers",
		Short: "Save the engines you use and pick the current one",
		Long: "Saves the address and the API key of your engines on this computer. The commands that call an engine use the " +
			"current one, or the one in --server or " + serverEnv + ". Without a subcommand it lists them. \"local\" always " +
			"exists: it is " + cliconfig.LocalURL + ". The key goes to the system keychain when there is one, and otherwise " +
			"to a file that only you can read.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return listServers(cmd.OutOrStdout(), asJSON) },
	}
	addJSONFlag(cmd, &asJSON)
	cmd.AddCommand(newServersAddCommand(), newServersUseCommand(), newServersRemoveCommand())
	return cmd
}

type serverRow struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Current bool   `json:"current"`
	// KeyIn is where the key is. The key is never printed.
	KeyIn string `json:"keyIn,omitempty"`
}

func listServers(w io.Writer, asJSON bool) error {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return err
	}
	cfg, err := store.Load()
	if err != nil {
		return err
	}
	current, err := resolveServer(cfg, "")
	if err != nil {
		return err
	}
	local, _ := cfg.Find(cliconfig.LocalName)
	rows := make([]serverRow, 0, len(cfg.Servers)+1)
	for _, s := range append(cfg.Servers, local) {
		rows = append(rows, serverRow{Name: s.Name, URL: s.URL, Current: s == current, KeyIn: s.KeyIn})
	}
	if asJSON {
		return printJSON(w, rows)
	}
	table := [][]string{{"", "NAME", "ADDRESS", "KEY"}}
	for _, r := range rows {
		mark, key := "", "none"
		if r.Current {
			mark = "*"
		}
		if r.KeyIn != "" {
			key = "in the " + r.KeyIn
		}
		table = append(table, []string{mark, r.Name, r.URL, key})
	}
	return printTable(w, table)
}

type serversAddFlags struct {
	keyStdin  bool
	keyInFile bool
	noKey     bool
	noCheck   bool
	use       bool
}

func newServersAddCommand() *cobra.Command {
	var flags serversAddFlags
	cmd := &cobra.Command{
		Use:   "add <name> <address>",
		Short: "Save an engine and its API key, or change a saved one",
		Long: "Asks for the API key without showing it, checks that the engine accepts it, and saves both. In a script, give " +
			"the key with --key-stdin. The first engine you save becomes the current one.",
		Example: "  fuse servers add production https://fuse.example.com\n" +
			"  printf %s \"$KEY\" | fuse servers add production https://fuse.example.com --key-stdin",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error { return addServer(cmd, args[0], args[1], flags) },
	}
	cmd.Flags().BoolVar(&flags.keyStdin, "key-stdin", false, "Read the API key from the standard input")
	cmd.Flags().BoolVar(&flags.noKey, "no-key", false, "Save without a key and do not ask for one")
	cmd.Flags().BoolVar(&flags.keyInFile, "key-in-file", false, "Keep the key in the file, not in the system keychain")
	cmd.Flags().BoolVar(&flags.noCheck, "no-check", false, "Save without calling the engine")
	cmd.Flags().BoolVar(&flags.use, "use", false, "Make it the current one")
	cmd.MarkFlagsMutuallyExclusive("key-stdin", "no-key")
	return cmd
}

func addServer(cmd *cobra.Command, name, address string, flags serversAddFlags) error {
	address, err := cliconfig.NormalizeURL(address)
	if err != nil {
		return usageError(err)
	}
	key, err := readKey(cmd, flags)
	if err != nil {
		return err
	}
	t := target{Name: name, URL: address, Key: key}
	if !flags.noCheck {
		if err := checkServer(cmd.Context(), t); err != nil {
			return fmt.Errorf("not saved: %w", err)
		}
	}
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return err
	}
	saved, err := store.Put(cliconfig.Server{Name: name, URL: address}, key, flags.keyInFile)
	if err != nil {
		return err
	}
	if flags.use {
		if _, err := store.Use(name); err != nil {
			return err
		}
	}
	cfg, err := store.Load()
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	switch saved.KeyIn {
	case cliconfig.KeyInKeychain:
		say(out, "Saved %s. The key is in the system keychain.", t)
	case cliconfig.KeyInFile:
		say(out, "Saved %s. The key is in %s, which only you can read.", t, store.Path)
	default:
		say(out, "Saved %s without a key.", t)
	}
	if key != "" && strings.HasPrefix(address, "http://") && !t.loopback() {
		say(cmd.ErrOrStderr(), "%s the address is http, so the key crosses the network without encryption.", yellow("Warning:"))
	}
	if cfg.Current == name {
		say(out, "It is the current server.")
	} else {
		say(out, "To make it the current one: fuse servers use %s", name)
	}
	return nil
}

func readKey(cmd *cobra.Command, flags serversAddFlags) (string, error) {
	switch {
	case flags.keyStdin:
		raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxKeyBytes))
		if err != nil {
			return "", err
		}
		key := strings.TrimSpace(string(raw))
		if key == "" {
			return "", usageError(errors.New("--key-stdin found no key in the standard input"))
		}
		return key, nil
	case flags.noKey || !interactive():
		return "", nil
	}
	_, _ = fmt.Fprint(cmd.ErrOrStderr(), "API key (empty for none): ")
	raw, err := term.ReadPassword(int(os.Stdin.Fd())) //nolint:gosec // G115: a file descriptor fits in an int
	say(cmd.ErrOrStderr(), "")
	return strings.TrimSpace(string(raw)), err
}

// checkServer calls the engine, and then a route that needs the key.
func checkServer(ctx context.Context, t target) error {
	ctx, cancel := context.WithTimeout(ctx, serverCheckTimeout)
	defer cancel()
	client, err := t.client()
	if err != nil {
		return err
	}
	if _, err := client.Health(ctx); err != nil {
		if fuse.StatusCode(err) != 0 {
			return fmt.Errorf("%s answers, but it is not a healthy Fuse engine: %w", t.URL, err)
		}
		return err
	}
	_, err = client.ListEnvironments(ctx)
	if fuse.IsUnauthorized(err) && t.Key == "" {
		return &exitError{code: exitServer, err: fmt.Errorf("%s needs an API key: use --key-stdin, or run this in a terminal to be asked for it", t.URL)}
	}
	return err
}

func newServersUseCommand() *cobra.Command {
	return &cobra.Command{
		Use:               "use <name>",
		Short:             "Pick the current engine",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeServers,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := cliconfig.DefaultStore()
			if err != nil {
				return err
			}
			server, err := store.Use(args[0])
			if err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "The current server is %s.", target{Name: server.Name, URL: server.URL})
			if other := os.Getenv(serverEnv); other != "" {
				say(cmd.ErrOrStderr(), "%s %s is set to %q and wins over it.", yellow("Warning:"), serverEnv, other)
			}
			return nil
		},
	}
}

func newServersRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:               "remove <name>",
		Aliases:           []string{"rm"},
		Short:             "Forget an engine and its key",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeServers,
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := cliconfig.DefaultStore()
			if err != nil {
				return err
			}
			if err := store.Remove(args[0]); err != nil {
				return err
			}
			say(cmd.OutOrStdout(), "Removed %s from this computer. Its API key still works until you revoke it.", args[0])
			return nil
		},
	}
}

// completeServers completes the names of the saved servers in the shell.
func completeServers(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	names := []string{cliconfig.LocalName}
	if store, err := cliconfig.DefaultStore(); err == nil && len(args) == 0 {
		if cfg, err := store.Load(); err == nil {
			for _, s := range cfg.Servers {
				names = append(names, s.Name)
			}
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
