package secretstore

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// fakeVault is the part of Vault's API the store uses. It hands out tokens t1, t2, ... and accepts
// only the last one.
type fakeVault struct {
	data   map[string]map[string]any
	logins int
	token  string
}

func (f *fakeVault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, body any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	if r.URL.Path == "/v1/auth/approle/login" {
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["role_id"] != "role" || in["secret_id"] != testSecret {
			reply(http.StatusBadRequest, map[string]any{"errors": []string{"invalid role or secret ID"}})
			return
		}
		f.logins++
		f.token = fmt.Sprintf("t%d", f.logins)
		reply(http.StatusOK, map[string]any{"auth": map[string]any{"client_token": f.token}})
		return
	}
	if r.Header.Get("X-Vault-Token") != f.token {
		reply(http.StatusForbidden, map[string]any{"errors": []string{"permission denied"}})
		return
	}
	data, ok := f.data[r.URL.Path]
	if !ok {
		reply(http.StatusNotFound, map[string]any{"errors": []string{}})
		return
	}
	reply(http.StatusOK, map[string]any{"data": map[string]any{"data": data, "metadata": map[string]any{"version": 1, "created_time": "2026-12-24T00:00:00Z"}}})
}

func newVaultForTest(t *testing.T, fake *fakeVault, cfg VaultConfig) *Vault {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	cfg.Mount, cfg.Prefix = "secret", "fuse"
	store, err := NewVault(cfg)
	require.NoError(t, err)
	return store
}

func testVaultData() map[string]map[string]any {
	return map[string]map[string]any{
		"/v1/secret/data/fuse/production/API_KEY":   {"value": "k-1"},
		"/v1/secret/data/fuse/production/cred/smtp": {"user": "ana", "port": 587},
		"/v1/secret/data/fuse/production/NO_VALUE":  {"other": "x"},
	}
}

func TestVault_Resolve(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "fixed")
	store := newVaultForTest(t, &fakeVault{data: testVaultData(), token: "fixed"}, VaultConfig{})
	tests := []struct {
		name        string
		environment string
		want        string
		missing     bool
	}{
		{name: "API_KEY", environment: "production", want: "k-1"},
		{name: secrets.CredentialSecretName("smtp", "user"), environment: "production", want: "ana"},
		{name: secrets.CredentialSecretName("smtp", "port"), environment: "production", want: "587"},
		{name: secrets.CredentialSecretName("smtp", "password"), environment: "production", missing: true},
		{name: "NO_VALUE", environment: "production", missing: true},
		{name: "API_KEY", environment: "staging", missing: true},
	}
	for _, tt := range tests {
		t.Run(tt.environment+"/"+tt.name, func(t *testing.T) {
			got, err := store.Resolve(t.Context(), secrets.Scope{Environment: tt.environment}, tt.name)
			if tt.missing {
				require.ErrorIs(t, err, secrets.ErrSecretNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Reveal())
		})
	}
}

func TestVault_Resolve_SignsInAgainWhenTheTokenExpires(t *testing.T) {
	fake := &fakeVault{data: testVaultData()}
	store := newVaultForTest(t, fake, VaultConfig{RoleID: "role", SecretID: testSecret})
	scope := secrets.Scope{Environment: "production"}

	for range 2 {
		_, err := store.Resolve(t.Context(), scope, "API_KEY")
		require.NoError(t, err)
	}
	assert.Equal(t, 1, fake.logins)

	fake.token = "revoked"
	_, err := store.Resolve(t.Context(), scope, "API_KEY")
	require.NoError(t, err)
	assert.Equal(t, 2, fake.logins)
}

func TestVault_Resolve_ErrorIsNotMissing(t *testing.T) {
	store := newVaultForTest(t, &fakeVault{}, VaultConfig{RoleID: "role", SecretID: "wrong"})

	_, err := store.Resolve(t.Context(), secrets.Scope{Environment: "production"}, "API_KEY")

	require.ErrorContains(t, err, "sign in")
	assert.NotErrorIs(t, err, secrets.ErrSecretNotFound)
}

func TestNewVault_NeedsAWayToSignIn(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	t.Setenv("HOME", t.TempDir())
	_, err := NewVault(VaultConfig{})
	require.ErrorContains(t, err, "VAULT_TOKEN")
}
