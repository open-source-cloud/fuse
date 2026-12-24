package transport

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// oauthAPI is an API and its token address. Only the last token it gave out is accepted.
type oauthAPI struct {
	issued  int
	revoked bool
	scope   string
	seen    []string
}

func (a *oauthAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/oauth/token" {
		id, secret, _ := r.BasicAuth()
		if id == "" {
			id, secret = r.FormValue("client_id"), r.FormValue("client_secret")
		}
		if id != "app" || secret != "p:w" || r.FormValue("grant_type") != "client_credentials" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":"invalid_client","error_description":"bad secret %s"}`, secret)
			return
		}
		a.issued, a.revoked, a.scope = a.issued+1, false, r.FormValue("scope")
		_, _ = fmt.Fprintf(w, `{"access_token":"t%d","token_type":"Bearer","expires_in":3600}`, a.issued)
		return
	}
	a.seen = append(a.seen, r.Header.Get("Authorization"))
	if a.revoked {
		w.WriteHeader(http.StatusUnauthorized)
	}
	_, _ = w.Write([]byte(`{}`))
}

func newOAuthTransport(t *testing.T) (*oauthAPI, FunctionTransport) {
	t.Helper()
	api := &oauthAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return api, NewRESTFunctionTransport(&workflow.HTTPOperation{
		BaseURL: srv.URL + "/v1", Method: "GET", Path: "/orders",
		Auth: []workflow.HTTPAuth{
			{Input: "oauth", Scheme: workflow.HTTPAuthBearer},
			{Input: "oauthClient", Scheme: workflow.HTTPAuthClientCredentials, TokenURL: "/oauth/token", Scopes: []string{"read", "write"}},
		},
	}, nil)
}

func TestREST_ClientCredentials(t *testing.T) {
	api, fn := newOAuthTransport(t)
	call := func(input map[string]any) workflow.FunctionOutputStatus {
		result, err := fn.ExecuteSync(restExecInfo(t, input))
		require.NoError(t, err)
		return result.Output.Status
	}
	client := map[string]any{"oauthClient": secrets.NewSecretValue("app:p:w")}

	assert.Equal(t, workflow.FunctionSuccess, call(client))
	assert.Equal(t, workflow.FunctionSuccess, call(client))
	assert.Equal(t, 1, api.issued, "a valid token is used again")
	assert.Equal(t, "read write", api.scope)

	api.revoked = true
	assert.Equal(t, workflow.FunctionError, call(client))
	assert.Equal(t, workflow.FunctionSuccess, call(client), "a refused token is replaced on the next call")

	call(map[string]any{"oauthClient": "app:p:w", "oauth": "mine"})
	assert.Equal(t, []string{"Bearer t1", "Bearer t1", "Bearer t1", "Bearer t2", "Bearer mine"}, api.seen)
}

func TestREST_ClientCredentials_Refused(t *testing.T) {
	api, fn := newOAuthTransport(t)

	result, _ := fn.ExecuteSync(restExecInfo(t, map[string]any{"oauthClient": "app:s3cret"}))

	assert.Equal(t, workflow.FunctionError, result.Output.Status)
	assert.Contains(t, result.Output.Data["error"], "HTTP 401: invalid_client")
	assert.NotContains(t, result.Output.Data["error"], "s3cret")
	assert.Empty(t, api.seen, "the API is not called without a token")

	result, _ = fn.ExecuteSync(restExecInfo(t, map[string]any{"oauthClient": "only-id"}))
	assert.Contains(t, result.Output.Data["error"], "client_id:client_secret")
}

func TestRESTOAuth_ErrorsLeaveOutTheAddress(t *testing.T) {
	srv := httptest.NewServer(nil)
	srv.Close()
	for name, base := range map[string]string{
		"no connection":               srv.URL + "/private",
		"address that does not parse": "http://name:private#x@host",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := new(tokenCache).clientCredentialsToken(t.Context(), http.DefaultClient,
				workflow.HTTPAuth{TokenURL: "oauth/token"}, base, "app:secret")

			require.Error(t, err)
			assert.NotContains(t, err.Error(), "private")
			assert.NotContains(t, err.Error(), "secret")
		})
	}
}
