package objectstore

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeS3Endpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		endpoint  string
		useSSL    bool
		wantHost  string
		wantSSL   bool
		wantError string
	}{
		{
			name:     "host port without scheme",
			endpoint: "localhost:9000",
			useSSL:   false,
			wantHost: "localhost:9000",
			wantSSL:  false,
		},
		{
			name:     "http URL strips scheme",
			endpoint: "http://localhost:4566",
			useSSL:   true,
			wantHost: "localhost:4566",
			wantSSL:  false,
		},
		{
			name:     "https URL enables TLS",
			endpoint: "https://s3.amazonaws.com",
			useSSL:   false,
			wantHost: "s3.amazonaws.com",
			wantSSL:  true,
		},
		{
			name:      "path in URL is rejected",
			endpoint:  "http://localhost:9000/bucket",
			wantError: "must not include a path",
		},
		{
			name:      "empty endpoint",
			endpoint:  "   ",
			wantError: "endpoint is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			host, secure, err := normalizeS3Endpoint(tt.endpoint, tt.useSSL)
			if tt.wantError != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantError)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantHost, host)
			assert.Equal(t, tt.wantSSL, secure)
		})
	}
}

func TestAWSS3Endpoint(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "https://s3.sa-east-1.amazonaws.com", awsS3Endpoint("sa-east-1"))
	assert.Equal(t, "https://s3.cn-north-1.amazonaws.com.cn", awsS3Endpoint("cn-north-1"))
}

// Another execution replaces the file at every request, so a read made of two requests would mix
// two versions or fail.
func TestS3ObjectStore_Get_readsAFileThatIsBeingReplaced(t *testing.T) {
	t.Parallel()
	var version atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return // the bucket exists
		}
		etag := fmt.Sprintf(`"v%d"`, version.Add(1))
		if want := r.Header.Get("If-Match"); want != "" && want != etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", "Thu, 24 Dec 2026 12:00:00 GMT")
		_, _ = w.Write([]byte("content"))
	}))
	t.Cleanup(server.Close)
	store, err := NewS3ObjectStore(t.Context(), S3Config{Endpoint: server.URL, Bucket: "files", Region: "auto", AccessKey: "key", SecretKey: "secret"})
	require.NoError(t, err)

	data, err := store.Get(t.Context(), "files/report.pdf")

	require.NoError(t, err)
	assert.Equal(t, "content", string(data))
	assert.EqualValues(t, 1, version.Load(), "one request reads the file")
}
