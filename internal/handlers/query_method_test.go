package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/stretchr/testify/assert"
)

func TestQueryAsPost(t *testing.T) {
	tests := []struct {
		name, method, contentType string
		want                      int
	}{
		{"query", MethodQuery, "application/json; charset=utf-8", http.StatusOK},
		{"post", http.MethodPost, "application/json", http.StatusOK},
		{"post without a type, as on the other routes", http.MethodPost, "", http.StatusOK},
		{"query without a type", MethodQuery, "", http.StatusBadRequest},
		{"query with another type", MethodQuery, "application/sql", http.StatusUnsupportedMediaType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var method, body string
			h := QueryAsPost(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				method, body = r.Method, string(raw)
			}))
			r := httptest.NewRequest(tt.method, "/v1/data-tables/products/query", strings.NewReader(`{"limit":1}`))
			if tt.contentType != "" {
				r.Header.Set("Content-Type", tt.contentType)
			}
			w := httptest.NewRecorder()

			h.ServeHTTP(w, r)

			assert.Equal(t, tt.want, w.Code)
			assert.Equal(t, "application/json", w.Header().Get("Accept-Query"))
			assert.Equal(t, tt.method, r.Method)
			if tt.want == http.StatusOK {
				assert.Equal(t, http.MethodPost, method)
				assert.JSONEq(t, `{"limit":1}`, body)
			} else {
				assert.Empty(t, method)
			}
		})
	}
}

func TestRequiredScope_AQueryOnlyReads(t *testing.T) {
	tests := []struct {
		method, path string
		want         auth.Scope
	}{
		{MethodQuery, "/v1/data-tables/products/query", auth.ScopeRead},
		{http.MethodPost, "/v1/data-tables/products/query", auth.ScopeRead},
		{MethodQuery, "/v1/graphql", auth.ScopeRead},
		{http.MethodPost, "/v1/graphql", auth.ScopeRead},
		{http.MethodPost, "/v1/schemas/orders/validate", auth.ScopeRead},
		{http.MethodPut, "/v1/schemas/orders/validate", auth.ScopeWrite},
		{http.MethodPut, "/v1/schemas/validate", auth.ScopeWrite},
		{http.MethodPost, "/v1/schemas/orders/versions/validate", auth.ScopeWrite},
		{http.MethodPost, "/v1/schemas/orders/rollback", auth.ScopeWrite},
		{http.MethodPut, "/v1/data-tables/products/query", auth.ScopeWrite},
		{http.MethodPut, "/v1/data-tables/query", auth.ScopeWrite},
		{http.MethodPost, "/v1/data-tables//query", auth.ScopeWrite},
		{http.MethodPost, "/v1/data-tables/a/b/query", auth.ScopeWrite},
		{MethodQuery, "/v1/workflows/trigger", auth.ScopeWrite},
	}
	for _, tt := range tests {
		got, protected := RequiredScope(httptest.NewRequest(tt.method, tt.path, http.NoBody))
		assert.True(t, protected)
		assert.Equal(t, tt.want, got, tt.method+" "+tt.path)
	}
}
