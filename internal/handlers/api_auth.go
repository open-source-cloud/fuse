package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/open-source-cloud/fuse/internal/auth"
	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/rs/zerolog/log"
)

const (
	// Unauthorized is the error code for a missing or invalid API key.
	Unauthorized = "UNAUTHORIZED"
	// Forbidden is the error code for a key without the scope a request needs.
	Forbidden = "FORBIDDEN"

	apiKeysPathPrefix = "/v1/api-keys" //nolint:gosec // G101 false positive: route path, not a secret

	// MCPPath is where the MCP server is mounted (#105).
	MCPPath = "/mcp"

	// A2APath is where workflows published as agents are mounted (ADR-0063).
	A2APath = "/a2a/"

	// ChatPath is where the chats with agents are mounted (ADR-0072).
	ChatPath = "/v1/chat/"

	workerPathPrefix = "/v1/worker/"

	dataTablesPathPrefix = "/v1/data-tables/"
	// schemasPathPrefix is the route of the workflow schemas.
	schemasPathPrefix = "/v1/schemas/"
)

type apiKeyContextKey struct{}

// APIKeyFromContext returns the API key that authenticated the request, if any.
func APIKeyFromContext(ctx context.Context) (*auth.APIKey, bool) {
	key, ok := ctx.Value(apiKeyContextKey{}).(*auth.APIKey)
	return key, ok
}

// RequiredScope returns the scope a request needs, and false when the route is open.
// Every /v1 route needs a key except webhooks, which verify their own signatures. Key
// management needs admin, the calls of workers need worker, reads need read, also those with a body
// (readsWithBody), and everything else needs write. CORS preflight requests carry no credentials, so
// they stay open. The MCP and A2A endpoints need read to
// connect; each call that changes something then goes through the API with the same key, so writes
// still need write.
func RequiredScope(r *http.Request) (auth.Scope, bool) {
	path := r.URL.Path
	if r.Method == http.MethodOptions {
		return "", false
	}
	if path == MCPPath || strings.HasPrefix(path, A2APath) {
		return auth.ScopeRead, true
	}
	if !strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1/hooks/") {
		return "", false
	}
	if path == apiKeysPathPrefix || strings.HasPrefix(path, apiKeysPathPrefix+"/") {
		return auth.ScopeAdmin, true
	}
	if strings.HasPrefix(path, workerPathPrefix) {
		return auth.ScopeWorker, true
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead || readsWithBody(r) {
		return auth.ScopeRead, true
	}
	return auth.ScopeWrite, true
}

// readsWithBody reports whether the request only reads although it has a body.
func readsWithBody(r *http.Request) bool {
	if r.Method != http.MethodPost && r.Method != MethodQuery {
		return false
	}
	if r.URL.Path == graphQLPath {
		return true
	}
	if schemaID, ok := strings.CutPrefix(r.URL.Path, schemasPathPrefix); ok {
		schemaID, isValidate := strings.CutSuffix(schemaID, "/validate")
		return r.Method == http.MethodPost && isValidate && schemaID != "" && !strings.Contains(schemaID, "/")
	}
	name, ok := strings.CutPrefix(r.URL.Path, dataTablesPathPrefix)
	name, isQuery := strings.CutSuffix(name, "/query")
	return ok && isQuery && name != "" && !strings.Contains(name, "/")
}

// NewAPIKeyMiddleware returns middleware that authenticates /v1 requests with
// "Authorization: Bearer <key>" (ADR-0034).
func NewAPIKeyMiddleware(svc services.APIKeyService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			required, protected := RequiredScope(r)
			if !protected {
				next.ServeHTTP(w, r)
				return
			}

			token, ok := bearerToken(r)
			if !ok {
				writeAuthError(w, http.StatusUnauthorized, Unauthorized, "missing API key: send Authorization: Bearer <key>")
				return
			}
			key, err := svc.Authenticate(token)
			if err != nil {
				if !errors.Is(err, services.ErrInvalidAPIKey) {
					log.Error().Err(err).Msg("API key authentication failed")
					writeAuthError(w, http.StatusInternalServerError, InternalServerError, "Internal server error")
					return
				}
				writeAuthError(w, http.StatusUnauthorized, Unauthorized, "invalid API key")
				return
			}
			if !key.Allows(required) {
				writeAuthError(w, http.StatusForbidden, Forbidden, "API key lacks the "+string(required)+" scope")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apiKeyContextKey{}, key)))
		})
	}
}

func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func writeAuthError(w http.ResponseWriter, status int, code, message string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="fuse"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(dtos.ErrorResponse{Message: message, Code: code, Fields: EmptyFields})
}
