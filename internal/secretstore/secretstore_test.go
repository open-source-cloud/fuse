package secretstore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

const testSecret = "secret"

// countingStore answers with a value per environment and counts the lookups.
type countingStore struct {
	calls int
	err   error
}

func (s *countingStore) Resolve(_ context.Context, scope secrets.Scope, name string) (secrets.SecretValue, error) {
	s.calls++
	return secrets.NewSecretValue(scope.Environment + ":" + name), s.err
}

func TestWithCache(t *testing.T) {
	next := &countingStore{}
	store := WithCache(next, 50*time.Millisecond)
	resolve := func(environment string) string {
		value, err := store.Resolve(t.Context(), secrets.Scope{Environment: environment}, "KEY")
		require.NoError(t, err)
		return value.Reveal()
	}

	assert.Equal(t, "staging:KEY", resolve("staging"))
	assert.Equal(t, "staging:KEY", resolve("staging"))
	assert.Equal(t, "production:KEY", resolve("production"), "environments do not share values")
	assert.Equal(t, 2, next.calls)

	time.Sleep(60 * time.Millisecond)
	resolve("staging")
	assert.Equal(t, 3, next.calls, "an old value is read again")
}

func TestWithCache_DoesNotKeepErrors(t *testing.T) {
	next := &countingStore{err: errors.New("sealed")}
	store := WithCache(next, time.Hour)

	_, err := store.Resolve(t.Context(), secrets.Scope{}, "KEY")
	require.Error(t, err)
	next.err = nil
	_, err = store.Resolve(t.Context(), secrets.Scope{}, "KEY")
	require.NoError(t, err)
}

func TestWithCache_Off(t *testing.T) {
	next := &countingStore{}
	assert.Same(t, next, WithCache(next, 0))
}

// A name comes from the workflow, so it must not lead out of the workflow's environment, whatever
// the service lets Fuse read.
func TestStores_RefuseANameThatLeavesTheEnvironment(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "t")
	vaultStore, err := NewVault(VaultConfig{Mount: "secret", Prefix: "fuse"})
	require.NoError(t, err)
	infisicalStore, err := NewInfisical(t.Context(), InfisicalConfig{
		SiteURL: srv.URL, ProjectID: "project", ClientID: "client", ClientSecret: testSecret, Path: "/fuse",
	})
	require.NoError(t, err)
	cloud := &cloudStore{cloud: "cloud", prefix: "fuse", entryName: pathName, read: func(context.Context, string) (string, error) {
		asked++
		return "leaked", nil
	}}
	fallback := &countingStore{}

	for storeName, store := range map[string]secrets.SecretStore{"vault": vaultStore, "infisical": infisicalStore, "cloud": cloud} {
		store = WithCache(WithFallback(store, fallback), time.Minute)
		for _, name := range []string{
			"../staging/API_KEY", "cred/../../staging/API_KEY", "..", ".", "", "/API_KEY", "cred//user", "cred/./user",
			"API_KEY/", "API_KEY?environment=staging", "%2e%2e/staging/API_KEY", `..\staging`, "A\nB",
		} {
			_, err := store.Resolve(t.Context(), secrets.Scope{Environment: "production"}, name)
			require.ErrorIs(t, err, ErrInvalidName, "%s %q", storeName, name)
		}
		for _, environment := range []string{"", "..", "production/../staging", "a/b"} {
			_, err := store.Resolve(t.Context(), secrets.Scope{Environment: environment}, "API_KEY")
			require.ErrorIs(t, err, ErrInvalidName, "%s %q", storeName, environment)
		}
	}
	assert.Zero(t, asked, "no service was asked")
	assert.Zero(t, fallback.calls)
}
