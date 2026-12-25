package objectstore

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signedRequests is an S3 server that keeps the access key and session token of each request.
type signedRequests struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newSignedRequests(t *testing.T) *signedRequests {
	t.Helper()
	s := &signedRequests{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		key, _, _ := strings.Cut(credential, "/")
		s.mu.Lock()
		defer s.mu.Unlock()
		s.seen = append(s.seen, key+" "+r.Header.Get("X-Amz-Security-Token"))
		w.Header().Set("ETag", `"1"`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *signedRequests) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

// withoutAWS hides the AWS settings of the machine that runs the test.
func withoutAWS(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "")
		}
	}
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server.URL
}

func roleJSON(key string, expires time.Time) string {
	return fmt.Sprintf(`{"Code":"Success","AccessKeyId":%q,"SecretAccessKey":"secret","Token":"token","Expiration":%q}`,
		key, expires.UTC().Format(time.RFC3339))
}

func tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("pod-token"), 0o600))
	return path
}

func TestS3ObjectStore_withoutKeys_usesTheRoleOfTheServer(t *testing.T) {
	inAnHour := time.Now().Add(time.Hour)
	tests := []struct {
		name  string
		setup func(t *testing.T)
	}{
		{name: "ECS task role", setup: func(t *testing.T) {
			t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", serve(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, roleJSON("ROLE", inAnHour))
			}))
		}},
		{name: "EKS Pod Identity", setup: func(t *testing.T) {
			t.Setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", tokenFile(t))
			t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "pod-token" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = fmt.Fprint(w, roleJSON("ROLE", inAnHour))
			}))
		}},
		{name: "EKS role of the service account", setup: func(t *testing.T) {
			t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/fuse")
			t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", tokenFile(t))
			t.Setenv("AWS_ENDPOINT_URL_STS", serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.FormValue("WebIdentityToken") != "pod-token" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>
					<AccessKeyId>ROLE</AccessKeyId><SecretAccessKey>secret</SecretAccessKey><SessionToken>token</SessionToken>
					<Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`,
					inAnHour.UTC().Format(time.RFC3339))
			}))
		}},
		{name: "EC2 instance profile", setup: func(t *testing.T) {
			t.Setenv("AWS_EC2_METADATA_DISABLED", "false")
			t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", serve(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/latest/api/token":
					w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
					_, _ = fmt.Fprint(w, "session")
				case strings.HasSuffix(r.URL.Path, "/fuse"):
					_, _ = fmt.Fprint(w, roleJSON("ROLE", inAnHour))
				case strings.Contains(r.URL.Path, "/iam/security-credentials"):
					_, _ = fmt.Fprint(w, "fuse")
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withoutAWS(t)
			tt.setup(t)
			server := newSignedRequests(t)

			store, err := NewS3ObjectStore(t.Context(), S3Config{Endpoint: server.URL, Bucket: "files", Region: "us-east-1"})
			require.NoError(t, err)
			require.NoError(t, store.Put(t.Context(), "a.json", []byte(`{}`)))

			assert.Equal(t, []string{"ROLE token", "ROLE token"}, server.all())
		})
	}
}

// Role credentials last a few hours, so a server that kept the first ones would stop working.
func TestS3ObjectStore_roleCredentials_areRenewed(t *testing.T) {
	withoutAWS(t)
	issued := 0
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", serve(t, func(w http.ResponseWriter, _ *http.Request) {
		issued++
		_, _ = fmt.Fprint(w, roleJSON(fmt.Sprintf("ROLE%d", issued), time.Now().Add(time.Second)))
	}))
	server := newSignedRequests(t)
	store, err := NewS3ObjectStore(t.Context(), S3Config{Endpoint: server.URL, Bucket: "files", Region: "us-east-1"})
	require.NoError(t, err)

	require.NoError(t, store.Put(t.Context(), "a.json", []byte(`{}`)))

	assert.Equal(t, []string{"ROLE1 token", "ROLE2 token"}, server.all())
}

func TestS3ObjectStore_ownKeys_winOverTheRole(t *testing.T) {
	withoutAWS(t)
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, roleJSON("ROLE", time.Now().Add(time.Hour)))
	}))
	server := newSignedRequests(t)

	_, err := NewS3ObjectStore(t.Context(), S3Config{
		Endpoint: server.URL, Bucket: "files", Region: "us-east-1", AccessKey: "OWN", SecretKey: "secret", SessionToken: "own-token",
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"OWN own-token"}, server.all())
}

func TestNewS3ObjectStore_credentialErrors(t *testing.T) {
	withoutAWS(t)
	server := newSignedRequests(t)
	tests := []struct {
		name      string
		accessKey string
		want      string
	}{
		{name: "no key and no role", want: "no access key is set and no AWS role was found"},
		{name: "half of a key", accessKey: "OWN", want: "set both the access key and the secret key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewS3ObjectStore(t.Context(), S3Config{Endpoint: server.URL, Bucket: "files", Region: "us-east-1", AccessKey: tt.accessKey})

			require.ErrorContains(t, err, tt.want)
		})
	}
	assert.Empty(t, server.all(), "nothing is sent unsigned")
}
