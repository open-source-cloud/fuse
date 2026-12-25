package handlers_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/handlers"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyMiddleware(t *testing.T) {
	svc := services.NewAPIKeyService(repositories.NewMemoryAPIKeyRepository(), &config.Config{})
	readKey, _, err := svc.Create("reader", []auth.Scope{auth.ScopeRead}, nil)
	require.NoError(t, err)
	writeKey, _, err := svc.Create("writer", []auth.Scope{auth.ScopeWrite}, nil)
	require.NoError(t, err)
	adminKey, _, err := svc.Create("admin", []auth.Scope{auth.ScopeAdmin}, nil)
	require.NoError(t, err)

	workerKey, _, err := svc.Create("erp server", []auth.Scope{auth.ScopeWorker}, nil, "acme/erp")
	require.NoError(t, err)

	var reachedWith *auth.APIKey
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedWith, _ = handlers.APIKeyFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	handler := handlers.NewAPIKeyMiddleware(svc)(next)

	tests := []struct {
		name       string
		method     string
		path       string
		header     string
		wantStatus int
		wantCode   string
	}{
		{name: "health stays open", method: http.MethodGet, path: "/health", wantStatus: http.StatusOK},
		{name: "readyz stays open", method: http.MethodGet, path: "/readyz", wantStatus: http.StatusOK},
		{name: "docs stay open", method: http.MethodGet, path: "/docs/index.html", wantStatus: http.StatusOK},
		{name: "webhooks verify their own signature", method: http.MethodPost, path: "/v1/hooks/github", wantStatus: http.StatusOK},
		{name: "CORS preflight stays open", method: http.MethodOptions, path: "/v1/schemas", wantStatus: http.StatusOK},
		{name: "missing key", method: http.MethodGet, path: "/v1/schemas", wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "wrong scheme", method: http.MethodGet, path: "/v1/schemas", header: "Basic " + readKey, wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "invalid key", method: http.MethodGet, path: "/v1/schemas", header: "Bearer fuse_000000000000_nope", wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "read key reads", method: http.MethodGet, path: "/v1/schemas", header: "Bearer " + readKey, wantStatus: http.StatusOK},
		{name: "read key cannot trigger", method: http.MethodPost, path: "/v1/workflows/trigger", header: "Bearer " + readKey, wantStatus: http.StatusForbidden, wantCode: handlers.Forbidden},
		{name: "write key triggers", method: http.MethodPost, path: "/v1/workflows/trigger", header: "bearer " + writeKey, wantStatus: http.StatusOK},
		{name: "write key cannot manage keys", method: http.MethodGet, path: "/v1/api-keys", header: "Bearer " + writeKey, wantStatus: http.StatusForbidden, wantCode: handlers.Forbidden},
		{name: "MCP needs a key", method: http.MethodPost, path: handlers.MCPPath, wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "read key connects to MCP", method: http.MethodPost, path: handlers.MCPPath, header: "Bearer " + readKey, wantStatus: http.StatusOK},
		{name: "a published agent needs a key", method: http.MethodPost, path: "/a2a/s1", wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "an agent card needs a key", method: http.MethodGet, path: "/a2a/s1/.well-known/agent-card.json", wantStatus: http.StatusUnauthorized, wantCode: handlers.Unauthorized},
		{name: "read key connects to a published agent", method: http.MethodPost, path: "/a2a/s1", header: "Bearer " + readKey, wantStatus: http.StatusOK},
		{name: "worker key takes steps", method: http.MethodPost, path: "/v1/worker/take", header: "Bearer " + workerKey, wantStatus: http.StatusOK},
		{name: "worker key reads nothing", method: http.MethodGet, path: "/v1/workflows", header: "Bearer " + workerKey, wantStatus: http.StatusForbidden, wantCode: handlers.Forbidden},
		{name: "worker key triggers nothing", method: http.MethodPost, path: "/v1/workflows/trigger", header: "Bearer " + workerKey, wantStatus: http.StatusForbidden, wantCode: handlers.Forbidden},
		{name: "read key takes no steps", method: http.MethodPost, path: "/v1/worker/take", header: "Bearer " + readKey, wantStatus: http.StatusForbidden, wantCode: handlers.Forbidden},
		{name: "admin key manages keys", method: http.MethodDelete, path: "/v1/api-keys/abc", header: "Bearer " + adminKey, wantStatus: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			reachedWith = nil
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()

			// Act
			handler.ServeHTTP(rec, req)

			// Assert
			assert.Equal(t, tt.wantStatus, rec.Code)
			if tt.wantCode != "" {
				var body dtos.ErrorResponse
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assert.Equal(t, tt.wantCode, body.Code)
				assert.Nil(t, reachedWith, "a rejected request must not reach the handler")
			}
			if tt.wantStatus == http.StatusUnauthorized {
				assert.NotEmpty(t, rec.Header().Get("WWW-Authenticate"))
			}
			if tt.header != "" && tt.wantStatus == http.StatusOK {
				assert.NotNil(t, reachedWith, "the authenticated key is passed on in the request context")
			}
		})
	}
}
