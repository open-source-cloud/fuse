package cli

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

// serverEnv picks the server of the commands that call one, like --server.
const serverEnv = "FUSE_SERVER"

const serverFlagHelp = "A saved server or an address. The default is " + serverEnv + ", then the server picked with fuse servers use"

// target is the engine a command calls.
type target struct {
	// Name is the saved name, or empty for an address that is not saved.
	Name string
	URL  string
	Key  string
	// KeyFrom says where the key comes from, for people.
	KeyFrom string
}

func (t target) String() string {
	if t.Name == "" {
		return t.URL
	}
	return fmt.Sprintf("%s (%s)", t.Name, t.URL)
}

func (t target) client() (*fuse.Client, error) {
	return newEngineClient(t.URL, t.Key)
}

// loopback reports whether the engine is on this computer.
func (t target) loopback() bool {
	u, err := url.Parse(t.URL)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
}

// resolveServer picks the server: the flag, FUSE_SERVER, the current one, then the local engine.
func resolveServer(cfg *cliconfig.Config, flag string) (cliconfig.Server, error) {
	want := cmp.Or(flag, os.Getenv(serverEnv), cfg.Current, cliconfig.LocalName)
	if !strings.Contains(want, "://") {
		server, err := cfg.Find(want)
		if err != nil {
			return server, fmt.Errorf("%w. Save it with: fuse servers add %s <address>", err, want)
		}
		return server, nil
	}
	address, err := cliconfig.NormalizeURL(want)
	if err != nil {
		return cliconfig.Server{}, usageError(err)
	}
	if saved, ok := cfg.FindURL(address); ok {
		return saved, nil
	}
	return cliconfig.Server{URL: address}, nil
}

// resolveTarget is resolveServer with the key: FUSE_API_KEY, then the one saved with the server.
func resolveTarget(flag string) (target, error) {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return target{}, err
	}
	cfg, err := store.Load()
	if err != nil {
		return target{}, err
	}
	server, err := resolveServer(cfg, flag)
	if err != nil {
		return target{}, err
	}
	return withKey(store, server)
}

func withKey(store *cliconfig.Store, server cliconfig.Server) (target, error) {
	t := target{Name: server.Name, URL: server.URL}
	if key := os.Getenv(apiKeyEnv); key != "" {
		t.Key, t.KeyFrom = key, apiKeyEnv
		return t, nil
	}
	key, err := store.Key(server)
	if err != nil {
		return t, fmt.Errorf("%w. Save it again with: fuse servers add %s %s, or set %s", err, server.Name, server.URL, apiKeyEnv)
	}
	if key != "" {
		t.Key, t.KeyFrom = key, "the "+server.KeyIn
	}
	return t, nil
}

func addServerFlag(cmd *cobra.Command, server *string) {
	cmd.Flags().StringVar(server, "server", "", serverFlagHelp)
}

// connect resolves the engine a command calls.
func connect(cmd *cobra.Command, server string) (target, *fuse.Client, error) {
	quietLog(cmd)
	t, err := resolveTarget(server)
	if err != nil {
		return t, nil, err
	}
	client, err := t.client()
	return t, client, err
}

// showTarget names the engine on stderr, so nobody changes the wrong one and the output stays clean.
func showTarget(cmd *cobra.Command, t target) {
	say(cmd.ErrOrStderr(), "%s", faint("server: "+t.String()))
}
