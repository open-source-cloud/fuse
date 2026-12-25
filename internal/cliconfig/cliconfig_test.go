package cliconfig

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeKeychain map[string]string

func (k fakeKeychain) Set(account, key string) error { k[account] = key; return nil }

func (k fakeKeychain) Delete(account string) error { delete(k, account); return nil }

func (k fakeKeychain) Get(account string) (string, error) {
	key, ok := k[account]
	if !ok {
		return "", errors.New("not found")
	}
	return key, nil
}

type noKeychain struct{}

func (noKeychain) Set(string, string) error   { return errors.New("no keychain") }
func (noKeychain) Get(string) (string, error) { return "", errors.New("no keychain") }
func (noKeychain) Delete(string) error        { return errors.New("no keychain") }

func newStore(t *testing.T, keychain Keychain) *Store {
	t.Helper()
	return &Store{Path: filepath.Join(t.TempDir(), "fuse", "config.json"), Keychain: keychain}
}

func TestStore_PutKeepsTheKeyOutOfTheFile(t *testing.T) {
	keychain := fakeKeychain{}
	store := newStore(t, keychain)

	saved, err := store.Put(Server{Name: "prod", URL: "https://fuse.example.com"}, "fuse_secret", false)

	require.NoError(t, err)
	assert.Equal(t, KeyInKeychain, saved.KeyIn)
	raw, err := os.ReadFile(store.Path)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "fuse_secret")
	key, err := store.Key(saved)
	require.NoError(t, err)
	assert.Equal(t, "fuse_secret", key)
}

func TestStore_PutWithoutKeychainUsesAPrivateFile(t *testing.T) {
	store := newStore(t, noKeychain{})

	saved, err := store.Put(Server{Name: "prod", URL: "https://fuse.example.com"}, "fuse_secret", false)

	require.NoError(t, err)
	assert.Equal(t, KeyInFile, saved.KeyIn)
	key, err := store.Key(saved)
	require.NoError(t, err)
	assert.Equal(t, "fuse_secret", key)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(store.Path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestStore_PutAgainWithAnotherAddressForgetsTheOldKey(t *testing.T) {
	keychain := fakeKeychain{}
	store := newStore(t, keychain)
	_, err := store.Put(Server{Name: "prod", URL: "https://old.example.com"}, "old", false)
	require.NoError(t, err)

	_, err = store.Put(Server{Name: "prod", URL: "https://new.example.com"}, "new", false)

	require.NoError(t, err)
	assert.Equal(t, fakeKeychain{"prod https://new.example.com": "new"}, keychain)
	cfg, err := store.Load()
	require.NoError(t, err)
	assert.Len(t, cfg.Servers, 1)
}

func TestStore_CurrentServer(t *testing.T) {
	store := newStore(t, fakeKeychain{})
	for _, name := range []string{"first", "second"} {
		_, err := store.Put(Server{Name: name, URL: "https://" + name + ".example.com"}, "", false)
		require.NoError(t, err)
	}
	current := func() string {
		cfg, err := store.Load()
		require.NoError(t, err)
		return cfg.Current
	}
	assert.Equal(t, "first", current(), "the first saved server becomes the current one")

	_, err := store.Use("second")
	require.NoError(t, err)
	assert.Equal(t, "second", current())

	_, err = store.Use("third")
	require.ErrorIs(t, err, ErrUnknownServer)

	require.NoError(t, store.Remove("second"))
	assert.Empty(t, current())

	server, err := store.Use(LocalName)
	require.NoError(t, err)
	assert.Equal(t, LocalURL, server.URL)
}

func TestStore_PutRefusesNames(t *testing.T) {
	for _, name := range []string{"", LocalName, "with space", "-flag", "a/b"} {
		_, err := newStore(t, fakeKeychain{}).Put(Server{Name: name, URL: "https://fuse.example.com"}, "", false)
		assert.Error(t, err, name)
	}
}

func TestStore_LoadSaysWhichFileIsBroken(t *testing.T) {
	store := newStore(t, fakeKeychain{})
	require.NoError(t, os.MkdirAll(filepath.Dir(store.Path), 0o700))
	require.NoError(t, os.WriteFile(store.Path, []byte("{"), 0o600))

	_, err := store.Load()

	require.ErrorContains(t, err, store.Path)
}

func TestNormalizeURL(t *testing.T) {
	spaced := " http://localhost:9090 "
	for address, want := range map[string]string{
		"https://Fuse.example.com/":     "https://fuse.example.com",
		spaced:                          "http://localhost:9090",
		"https://example.com/fuse/":     "https://example.com/fuse",
		"fuse.example.com":              "",
		"localhost:9090":                "",
		"ftp://example.com":             "",
		"https://me:secret@example.com": "",
		"https://example.com?key=1":     "",
	} {
		got, err := NormalizeURL(address)
		assert.Equal(t, want, got, address)
		assert.Equal(t, want == "", err != nil, address)
	}
}
