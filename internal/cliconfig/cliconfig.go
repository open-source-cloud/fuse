// Package cliconfig keeps what the fuse command remembers on a computer: the saved servers, which
// one is current and the last run of each. It is a JSON file only its user can read.
package cliconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const (
	// PathEnv is the variable that replaces the path of the file.
	PathEnv = "FUSE_CONFIG"
	// LocalName is the server that always exists: an engine on this computer.
	LocalName = "local"
	// LocalURL is the address of LocalName.
	LocalURL = "http://localhost:9090"
)

// Places a key is kept in.
const (
	KeyInKeychain = "keychain"
	KeyInFile     = "file"
)

// ErrUnknownServer is returned for a name that is not saved.
var ErrUnknownServer = errors.New("no saved server with this name")

var serverName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Server is a saved engine.
type Server struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// KeyIn is where the API key is, one of the KeyIn constants, or empty without a key.
	KeyIn string `json:"keyIn,omitempty"`
	// Key is the API key, only when KeyIn is KeyInFile.
	Key string `json:"key,omitempty"`
}

// Config is the content of the file.
type Config struct {
	Current string   `json:"current,omitempty"`
	Servers []Server `json:"servers"`
	// LastRuns has the last run started on each server, by address.
	LastRuns map[string]string `json:"lastRuns,omitempty"`
}

// Store reads and writes the file and the keys.
type Store struct {
	Path     string
	Keychain Keychain
}

// DefaultStore uses FUSE_CONFIG or the configuration folder of the user, and the system keychain.
func DefaultStore() (*Store, error) {
	path, err := defaultPath()
	if err != nil {
		return nil, err
	}
	return &Store{Path: path, Keychain: SystemKeychain{}}, nil
}

func defaultPath() (string, error) {
	if path := os.Getenv(PathEnv); path != "" {
		return path, nil
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" && runtime.GOOS == "windows" {
		var err error
		if dir, err = os.UserConfigDir(); err != nil {
			return "", err
		}
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "fuse", "config.json"), nil
}

// Load reads the file. A file that does not exist is an empty configuration.
func (s *Store) Load() (*Config, error) {
	cfg := &Config{}
	raw, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the saved servers: %w", err)
	}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON, correct or delete it: %w", s.Path, err)
	}
	return cfg, nil
}

// Save replaces the file, readable by its user only.
func (s *Store) Save(cfg *Config) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("save the servers: %w", err)
	}
	// os.CreateTemp gives the file mode 0600, and the rename keeps it.
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return fmt.Errorf("save the servers: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, writeErr := tmp.Write(append(raw, '\n'))
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("save the servers: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.Path); err != nil {
		return fmt.Errorf("save the servers: %w", err)
	}
	return nil
}

// Find returns a saved server, or the local one.
func (c *Config) Find(name string) (Server, error) {
	if i := c.index(name); i >= 0 {
		return c.Servers[i], nil
	}
	if name == LocalName {
		return Server{Name: LocalName, URL: LocalURL}, nil
	}
	return Server{}, fmt.Errorf("%w: %q", ErrUnknownServer, name)
}

// FindURL returns the saved server with an address.
func (c *Config) FindURL(address string) (Server, bool) {
	i := slices.IndexFunc(c.Servers, func(s Server) bool { return s.URL == address })
	if i < 0 {
		return Server{}, false
	}
	return c.Servers[i], true
}

func (c *Config) index(name string) int {
	return slices.IndexFunc(c.Servers, func(s Server) bool { return s.Name == name })
}

// Put saves a server with its key, replacing one with the same name. The key goes to the system
// keychain, or to the file when inFile is set or there is no keychain. It returns the saved server.
func (s *Store) Put(server Server, key string, inFile bool) (Server, error) {
	if server.Name == LocalName {
		return Server{}, fmt.Errorf("%q is always %s: pick another name", LocalName, LocalURL)
	}
	if !serverName.MatchString(server.Name) {
		return Server{}, errors.New("a server name has letters, digits, dots, - and _, and starts with a letter or a digit")
	}
	cfg, err := s.Load()
	if err != nil {
		return Server{}, err
	}
	i := cfg.index(server.Name)
	if i >= 0 {
		// Saving again is how to get past a keychain that lost the key, so a failure here does not stop it.
		_ = s.forgetKey(cfg.Servers[i])
	}
	server.KeyIn, server.Key = "", ""
	if key != "" {
		server.KeyIn = KeyInKeychain
		if inFile || s.Keychain.Set(account(server), key) != nil {
			server.KeyIn, server.Key = KeyInFile, key
		}
	}
	if i >= 0 {
		cfg.Servers[i] = server
	} else {
		cfg.Servers = append(cfg.Servers, server)
	}
	if cfg.Current == "" {
		cfg.Current = server.Name
	}
	return server, s.Save(cfg)
}

// Use makes a server the current one.
func (s *Store) Use(name string) (Server, error) {
	cfg, err := s.Load()
	if err != nil {
		return Server{}, err
	}
	server, err := cfg.Find(name)
	if err != nil {
		return Server{}, err
	}
	cfg.Current = server.Name
	return server, s.Save(cfg)
}

// Remove forgets a server and its key.
func (s *Store) Remove(name string) error {
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	i := cfg.index(name)
	if i < 0 {
		return fmt.Errorf("%w: %q", ErrUnknownServer, name)
	}
	if err := s.forgetKey(cfg.Servers[i]); err != nil {
		return err
	}
	delete(cfg.LastRuns, cfg.Servers[i].URL)
	cfg.Servers = slices.Delete(cfg.Servers, i, i+1)
	if cfg.Current == name {
		cfg.Current = ""
	}
	return s.Save(cfg)
}

// Key returns the API key of a server, empty when it has none.
func (s *Store) Key(server Server) (string, error) {
	if server.KeyIn != KeyInKeychain {
		return server.Key, nil
	}
	key, err := s.Keychain.Get(account(server))
	if err != nil {
		return "", fmt.Errorf("read the key of %s from the system keychain: %w", server.Name, err)
	}
	return key, nil
}

func (s *Store) forgetKey(server Server) error {
	if server.KeyIn != KeyInKeychain {
		return nil
	}
	if err := s.Keychain.Delete(account(server)); err != nil {
		return fmt.Errorf("delete the key of %s from the system keychain: %w", server.Name, err)
	}
	return nil
}

// account names a key in the keychain. It has the address, so a key never goes to another one.
func account(server Server) string {
	return server.Name + " " + server.URL
}

// SetLastRun remembers the last run started on an address.
func (s *Store) SetLastRun(address, workflowID string) error {
	cfg, err := s.Load()
	if err != nil {
		return err
	}
	if cfg.LastRuns == nil {
		cfg.LastRuns = map[string]string{}
	}
	cfg.LastRuns[address] = workflowID
	return s.Save(cfg)
}

// NormalizeURL checks the address of an engine and removes the slash at its end.
func NormalizeURL(address string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an address: use one like https://fuse.example.com", address)
	}
	if u.User != nil {
		return "", errors.New("leave the user and password out of the address")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("leave ? and # out of the address")
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}
