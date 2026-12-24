package secretstore

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// newInfisicalForTest serves values by "slug path key".
func newInfisicalForTest(t *testing.T, values map[string]string, cfg InfisicalConfig) *Infisical {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply := func(status int, body any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		if r.URL.Path == "/api/v1/auth/universal-auth/login" {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["clientSecret"] != testSecret {
				reply(http.StatusUnauthorized, map[string]any{"message": "Invalid credentials"})
				return
			}
			reply(http.StatusOK, map[string]any{"accessToken": "t1", "expiresIn": 7200, "accessTokenMaxTTL": 7200, "tokenType": "Bearer"})
			return
		}
		q := r.URL.Query()
		key := path.Base(r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer t1" || q.Get("workspaceId") != "project" {
			reply(http.StatusForbidden, map[string]any{"message": "forbidden"})
			return
		}
		value, ok := values[q.Get("environment")+" "+q.Get("secretPath")+" "+key]
		if !ok {
			reply(http.StatusNotFound, map[string]any{"message": "Secret not found"})
			return
		}
		reply(http.StatusOK, map[string]any{"secret": map[string]any{"secretKey": key, "secretValue": value}})
	}))
	t.Cleanup(srv.Close)
	cfg.SiteURL, cfg.ProjectID, cfg.ClientID = srv.URL, "project", "client"
	store, err := NewInfisical(t.Context(), cfg)
	require.NoError(t, err)
	return store
}

func TestInfisical_Resolve(t *testing.T) {
	store := newInfisicalForTest(t, map[string]string{
		"prod /fuse API_KEY":        "k-1",
		"prod /fuse/cred/smtp user": "ana",
		"staging /fuse API_KEY":     "k-2",
	}, InfisicalConfig{ClientSecret: testSecret, Path: "/fuse", Environments: map[string]string{"default": "prod"}})
	tests := []struct {
		name        string
		environment string
		want        string
		missing     bool
	}{
		{name: "API_KEY", environment: "default", want: "k-1"},
		{name: "API_KEY", environment: "staging", want: "k-2"},
		{name: secrets.CredentialSecretName("smtp", "user"), environment: "default", want: "ana"},
		{name: "OTHER", environment: "default", missing: true},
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

func TestInfisical_Resolve_FailedSignIn(t *testing.T) {
	store := newInfisicalForTest(t, nil, InfisicalConfig{ClientSecret: "wrong"})

	_, err := store.Resolve(t.Context(), secrets.Scope{Environment: "default"}, "API_KEY")

	require.ErrorContains(t, err, "sign in")
	assert.NotErrorIs(t, err, secrets.ErrSecretNotFound)
}

func TestNewInfisical_MissingSettings(t *testing.T) {
	_, err := NewInfisical(t.Context(), InfisicalConfig{ProjectID: "project"})
	require.ErrorContains(t, err, "SECRETS_INFISICAL_CLIENT_ID")
}
