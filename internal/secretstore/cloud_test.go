package secretstore

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	azfake "github.com/Azure/azure-sdk-for-go/sdk/azcore/fake"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	azsecretsfake "github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets/fake"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

const smtpObject = `{"user":"ana","port":587}`

// newAWSServer serves entries by name for Secrets Manager and Parameter Store.
func newAWSServer(t *testing.T, entries map[string]string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			SecretID       string `json:"SecretId"`
			Name           string
			WithDecryption bool
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		reply := func(missing string, body any) {
			if _, ok := entries[in.SecretID+in.Name]; !ok {
				w.WriteHeader(http.StatusBadRequest)
				body = map[string]string{"__type": missing}
			}
			_ = json.NewEncoder(w).Encode(body)
		}
		switch r.Header.Get("X-Amz-Target") {
		case "secretsmanager.GetSecretValue":
			reply("ResourceNotFoundException", map[string]string{"SecretString": entries[in.SecretID]})
		case "AmazonSSM.GetParameter":
			value := entries[in.Name]
			if !in.WithDecryption {
				value = "encrypted"
			}
			reply("ParameterNotFound", map[string]any{"Parameter": map[string]string{"Value": value}})
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
}

type fakeGoogle struct {
	secretmanagerpb.UnimplementedSecretManagerServiceServer
	entries map[string]string
}

func (f *fakeGoogle) AccessSecretVersion(_ context.Context, in *secretmanagerpb.AccessSecretVersionRequest) (*secretmanagerpb.AccessSecretVersionResponse, error) {
	value, ok := f.entries[in.GetName()]
	if !ok {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return &secretmanagerpb.AccessSecretVersionResponse{Payload: &secretmanagerpb.SecretPayload{Data: []byte(value)}}, nil
}

func newGoogleForTest(t *testing.T, entries map[string]string) secrets.SecretStore {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	secretmanagerpb.RegisterSecretManagerServiceServer(srv, &fakeGoogle{entries: entries})
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	store, err := NewGCPSecretManager(t.Context(), "acme", "fuse",
		option.WithEndpoint(listener.Addr().String()), option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())))
	require.NoError(t, err)
	return store
}

func newAzureForTest(t *testing.T, entries map[string]string) secrets.SecretStore {
	t.Helper()
	srv := azsecretsfake.Server{
		GetSecret: func(_ context.Context, name, _ string, _ *azsecrets.GetSecretOptions) (resp azfake.Responder[azsecrets.GetSecretResponse], errResp azfake.ErrorResponder) {
			value, ok := entries[name]
			if !ok {
				errResp.SetResponseError(http.StatusNotFound, "SecretNotFound")
				return
			}
			resp.SetResponse(http.StatusOK, azsecrets.GetSecretResponse{Secret: azsecrets.Secret{Value: &value}}, nil)
			return
		},
	}
	store, err := newAzureKeyVault("https://acme.vault.azure.net", "fuse", &azfake.TokenCredential{},
		&azsecrets.ClientOptions{ClientOptions: azcore.ClientOptions{Transport: azsecretsfake.NewServerTransport(&srv)}})
	require.NoError(t, err)
	return store
}

func TestCloudStores_Resolve(t *testing.T) {
	stores := map[string]func(t *testing.T) secrets.SecretStore{
		"aws secrets manager": func(t *testing.T) secrets.SecretStore {
			newAWSServer(t, map[string]string{"fuse/production/API_KEY": "k-1", "fuse/production/cred/smtp.eu": smtpObject})
			store, err := NewAWSSecretsManager(t.Context(), "fuse")
			require.NoError(t, err)
			return store
		},
		"aws parameter store": func(t *testing.T) secrets.SecretStore {
			newAWSServer(t, map[string]string{
				"/fuse/production/API_KEY":           "k-1",
				"/fuse/production/cred/smtp.eu/user": "ana",
				"/fuse/production/cred/smtp.eu/port": "587",
			})
			store, err := NewAWSParameterStore(t.Context(), "fuse")
			require.NoError(t, err)
			return store
		},
		"google secret manager": func(t *testing.T) secrets.SecretStore {
			return newGoogleForTest(t, map[string]string{
				"projects/acme/secrets/fuse--production--API_KEY/versions/latest":       "k-1",
				"projects/acme/secrets/fuse--production--cred--smtp_eu/versions/latest": smtpObject,
			})
		},
		"azure key vault": func(t *testing.T) secrets.SecretStore {
			return newAzureForTest(t, map[string]string{
				"fuse--production--API-KEY":       "k-1",
				"fuse--production--cred--smtp-eu": smtpObject,
			})
		},
	}
	tests := []struct {
		name        string
		environment string
		want        string
		missing     bool
	}{
		{name: "API_KEY", environment: "production", want: "k-1"},
		{name: secrets.CredentialSecretName("smtp.eu", "user"), environment: "production", want: "ana"},
		{name: secrets.CredentialSecretName("smtp.eu", "port"), environment: "production", want: "587"},
		{name: secrets.CredentialSecretName("smtp.eu", "password"), environment: "production", missing: true},
		{name: "OTHER", environment: "production", missing: true},
		{name: "API_KEY", environment: "staging", missing: true},
	}
	for cloud, open := range stores {
		t.Run(cloud, func(t *testing.T) {
			store := open(t)
			for _, tt := range tests {
				got, err := store.Resolve(t.Context(), secrets.Scope{Environment: tt.environment}, tt.name)
				if tt.missing {
					require.ErrorIs(t, err, secrets.ErrSecretNotFound, tt.name)
					continue
				}
				require.NoError(t, err, tt.name)
				assert.Equal(t, tt.want, got.Reveal(), tt.name)
			}
		})
	}
}

func TestCloudStore_CredentialMustBeAnObject(t *testing.T) {
	store := newAzureForTest(t, map[string]string{"fuse--production--cred--smtp": "p4ssword"})

	_, err := store.Resolve(t.Context(), secrets.Scope{Environment: "production"}, secrets.CredentialSecretName("smtp", "user"))

	require.ErrorContains(t, err, "JSON object")
	assert.NotContains(t, err.Error(), "p4ssword")
	assert.NotErrorIs(t, err, secrets.ErrSecretNotFound)
}

func TestFlatName_KeepsEnvironmentsApart(t *testing.T) {
	name, err := azureName("fuse", "eu-west", "API_KEY")
	require.NoError(t, err)
	assert.Equal(t, "fuse--eu-west--API-KEY", name)
	for _, environment := range []string{"", "eu--west", "eu-", "eu.west"} {
		_, err := gcpName("fuse", environment, "X")
		require.Error(t, err, environment)
		_, err = azureName("fuse", environment, "X")
		require.Error(t, err, environment)
	}
	_, err = azureName("fuse", "eu_west", "X")
	require.Error(t, err, "Azure has no underscore, so eu_west would read eu-west")
}

func TestWithFallback(t *testing.T) {
	scope := secrets.Scope{Environment: "production"}
	first, next := secrets.NewMemorySecretStore(), secrets.NewMemorySecretStore()
	require.NoError(t, first.Set(t.Context(), scope, "BOTH", "first"))
	require.NoError(t, next.Set(t.Context(), scope, "BOTH", "next"))
	require.NoError(t, next.Set(t.Context(), scope, "NEXT", "next"))
	store := WithFallback(first, next)

	for name, want := range map[string]string{"BOTH": "first", "NEXT": "next"} {
		got, err := store.Resolve(t.Context(), scope, name)
		require.NoError(t, err)
		assert.Equal(t, want, got.Reveal())
	}
	_, err := store.Resolve(t.Context(), scope, "NONE")
	require.ErrorIs(t, err, secrets.ErrSecretNotFound)

	broken := WithFallback(&countingStore{err: errors.New("sealed")}, next)
	_, err = broken.Resolve(t.Context(), scope, "NEXT")
	require.ErrorContains(t, err, "sealed", "an outage does not switch to another value")
}

func TestWithManagedFallback(t *testing.T) {
	scope := secrets.Scope{Environment: "production"}
	first, next := secrets.NewMemorySecretStore(), secrets.NewMemorySecretStore()
	require.NoError(t, next.Set(t.Context(), scope, "KEY", "next"))
	store := WithManagedFallback(first, next)
	resolve := func() string {
		value, err := store.Resolve(t.Context(), scope, "KEY")
		require.NoError(t, err)
		return value.Reveal()
	}

	assert.Equal(t, "next", resolve())
	require.NoError(t, store.Set(t.Context(), scope, "KEY", "first"))
	assert.Equal(t, "first", resolve())
	names, err := store.List(t.Context(), scope.Environment)
	require.NoError(t, err)
	assert.Equal(t, []string{"KEY"}, names)
	require.NoError(t, store.Delete(t.Context(), scope, "KEY"))
	assert.Equal(t, "next", resolve(), "the other store is never changed")
}
