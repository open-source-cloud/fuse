package fuse_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// recordedRequest is what the fake engine saw.
type recordedRequest struct {
	Method  string
	Path    string
	RawPath string
	Query   string
	Header  http.Header
	Body    []byte
}

// newFakeEngine starts a server that records the request and answers with status and body.
func newFakeEngine(t *testing.T, status int, body string) (*httptest.Server, *recordedRequest) {
	t.Helper()
	rec := &recordedRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*rec = recordedRequest{
			Method:  r.Method,
			Path:    r.URL.Path,
			RawPath: r.URL.EscapedPath(),
			Query:   r.URL.RawQuery,
			Header:  r.Header.Clone(),
			Body:    raw,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func newTestClient(t *testing.T, baseURL string, opts ...fuse.Option) *fuse.Client {
	t.Helper()
	c, err := fuse.NewClient(baseURL, opts...)
	require.NoError(t, err)
	return c
}

func TestNewClient_InvalidBaseURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
	}{
		{name: "empty", baseURL: ""},
		{name: "blank", baseURL: "   "},
		{name: "no scheme", baseURL: "localhost:9090"},
		{name: "unsupported scheme", baseURL: "grpc://localhost:9090"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			c, err := fuse.NewClient(tt.baseURL)

			// Assert
			require.Error(t, err)
			assert.Nil(t, c)
		})
	}
}

func TestNewClient_TrimsTrailingSlash(t *testing.T) {
	c := newTestClient(t, "https://example.com/fuse/")
	assert.Equal(t, "https://example.com/fuse", c.BaseURL())
}

func TestClient_SendsDefaultHeaders(t *testing.T) {
	// Arrange
	srv, rec := newFakeEngine(t, http.StatusOK, `{"message":"OK"}`)
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.Health(context.Background())

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "application/json", rec.Header.Get("Accept"))
	assert.Equal(t, fuse.DefaultUserAgent, rec.Header.Get("User-Agent"))
	assert.Empty(t, rec.Header.Get("Authorization"))
	assert.Empty(t, rec.Header.Get("Content-Type"), "GET without body has no content type")
}

func TestClient_AuthOptions(t *testing.T) {
	tests := []struct {
		name string
		opt  fuse.Option
		want string
	}{
		{name: "api key", opt: fuse.WithAPIKey("fk_live_123"), want: "Bearer fk_live_123"},
		{name: "basic auth", opt: fuse.WithBasicAuth("admin", "secret"), want: "Basic YWRtaW46c2VjcmV0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv, rec := newFakeEngine(t, http.StatusOK, `{"message":"OK"}`)
			c := newTestClient(t, srv.URL, tt.opt)

			// Act
			_, err := c.Health(context.Background())

			// Assert
			require.NoError(t, err)
			assert.Equal(t, tt.want, rec.Header.Get("Authorization"))
		})
	}
}

func TestClient_CustomHeaderAndUserAgent(t *testing.T) {
	// Arrange
	srv, rec := newFakeEngine(t, http.StatusOK, `{"message":"OK"}`)
	c := newTestClient(t, srv.URL, fuse.WithHeader("X-Tenant", "acme"), fuse.WithUserAgent("uranus-cloud/1.0"))

	// Act
	_, err := c.Health(context.Background())

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "acme", rec.Header.Get("X-Tenant"))
	assert.Equal(t, "uranus-cloud/1.0", rec.Header.Get("User-Agent"))
}

func TestClient_KeepsBasePathPrefix(t *testing.T) {
	// Arrange
	srv, rec := newFakeEngine(t, http.StatusOK, `{"workflowId":"wf-1","status":"running"}`)
	c := newTestClient(t, srv.URL+"/fuse")

	// Act
	_, err := c.GetWorkflow(context.Background(), "wf-1")

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "/fuse/v1/workflows/wf-1", rec.Path)
}

func TestClient_EscapesPathSegments(t *testing.T) {
	// Arrange
	srv, rec := newFakeEngine(t, http.StatusOK, `{}`)
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.GetSchema(context.Background(), "team a/b")

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "/v1/schemas/team%20a%2Fb", rec.RawPath)
}

func TestClient_WithHTTPClientIsUsed(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusOK, `{"message":"OK"}`)
	called := false
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		return http.DefaultTransport.RoundTrip(r)
	})}
	c := newTestClient(t, srv.URL, fuse.WithHTTPClient(hc))

	// Act
	_, err := c.Health(context.Background())

	// Assert
	require.NoError(t, err)
	assert.True(t, called)
}

func TestClient_WithTimeoutAbortsSlowEngine(t *testing.T) {
	slow := func(t *testing.T) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	tests := []struct {
		name string
		opts func(hc *http.Client) []fuse.Option
	}{
		{name: "alone", opts: func(*http.Client) []fuse.Option {
			return []fuse.Option{fuse.WithTimeout(20 * time.Millisecond)}
		}},
		{name: "before WithHTTPClient", opts: func(hc *http.Client) []fuse.Option {
			return []fuse.Option{fuse.WithTimeout(20 * time.Millisecond), fuse.WithHTTPClient(hc)}
		}},
		{name: "after WithHTTPClient", opts: func(hc *http.Client) []fuse.Option {
			return []fuse.Option{fuse.WithHTTPClient(hc), fuse.WithTimeout(20 * time.Millisecond)}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			hc := &http.Client{}
			c := newTestClient(t, slow(t), tt.opts(hc)...)

			// Act
			_, err := c.Health(context.Background())

			// Assert
			require.Error(t, err)
			assert.Zero(t, fuse.StatusCode(err), "a transport error is not an API error")
			assert.Zero(t, hc.Timeout, "the caller's client is not changed")
		})
	}
}

func TestClient_InvalidJSONResponse(t *testing.T) {
	// Arrange
	srv, _ := newFakeEngine(t, http.StatusOK, `not json`)
	c := newTestClient(t, srv.URL)

	// Act
	_, err := c.Health(context.Background())

	// Assert
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decode response")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
