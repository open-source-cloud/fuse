package handlers

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/mocks"
	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newWebhookHandler returns a handler over a graph service holding one schema with the given
// webhook config, and a secret store with a "hook-secret" secret and a "meta" credential.
func newWebhookHandler(t *testing.T, cfg *internalworkflow.WebhookConfig) *WebhookHandler {
	t.Helper()
	pkgRegistry := packages.NewPackageRegistry()
	pkgSvc := services.NewPackageService(repositories.NewMemoryPackageRepository(), pkgRegistry,
		packages.NewInternal(llm.NewRegistry(nil, ""), pkgRegistry, nil))
	require.NoError(t, pkgSvc.RegisterInternalPackages())
	graphService := services.NewGraphService(repositories.NewMemoryGraphRepository(), pkgRegistry, nil)

	schema := mocks.SmallTestGraphSchema()
	schema.TriggerConfig = &internalworkflow.TriggerConfig{Type: internalworkflow.TriggerWebhook, Webhook: cfg}
	_, err := graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)

	store := secrets.NewMemorySecretStore()
	ctx := context.Background()
	scope := secrets.Scope{Environment: "default"}
	require.NoError(t, store.Set(ctx, scope, "hook-secret", testWebhookSecret))
	require.NoError(t, store.Set(ctx, scope, secrets.CredentialSecretName("meta", "verifyToken"), "meta-token"))

	return &WebhookHandler{
		graphService:       graphService,
		secretStore:        store,
		defaultEnvironment: "default",
		now:                time.Now,
	}
}

func TestWebhookHandler_Challenge_MetaHandshake(t *testing.T) {
	cfg := &internalworkflow.WebhookConfig{
		Path:      "/whatsapp",
		Challenge: &internalworkflow.WebhookChallenge{VerifyToken: "{{credential:meta.verifyToken}}"},
	}
	h := newWebhookHandler(t, cfg)
	tests := []struct {
		name     string
		query    url.Values
		wantCode int
		wantBody string
	}{
		{name: "match", query: url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {"meta-token"}, "hub.challenge": {"1158201444"}}, wantCode: 200, wantBody: "1158201444"},
		{name: "wrong token", query: url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {"nope"}, "hub.challenge": {"1"}}, wantCode: 403, wantBody: "forbidden"},
		{name: "wrong mode", query: url.Values{"hub.mode": {"other"}, "hub.verify_token": {"meta-token"}, "hub.challenge": {"1"}}, wantCode: 403, wantBody: "forbidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body := h.challenge(context.Background(), cfg, tt.query)

			assert.Equal(t, tt.wantCode, code)
			assert.Equal(t, tt.wantBody, body)
		})
	}
}

func TestWebhookHandler_Verify_SecretFromStore(t *testing.T) {
	// Arrange: the secret lives in the secret store, the schema only references it
	cfg := &internalworkflow.WebhookConfig{Path: "/github", Secret: "{{secret:hook-secret}}"}
	h := newWebhookHandler(t, cfg)
	good := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(sign(testWebhookSecret, testBody))}}
	bad := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(sign("not-the-secret", testBody))}}

	// Act
	_, okErr := h.verify(context.Background(), cfg, "default", good, testBody)
	header, badErr := h.verify(context.Background(), cfg, "default", bad, testBody)
	_, otherEnvErr := h.verify(context.Background(), cfg, "production", good, testBody)

	// Assert
	assert.NoError(t, okErr)
	assert.ErrorIs(t, badErr, errInvalidSignature)
	assert.Equal(t, "X-Hub-Signature-256", header)
	assert.ErrorIs(t, otherEnvErr, errSecretUnavailable)
}

func TestWebhookHandler_Verify_LiteralSecretAndNoSecret(t *testing.T) {
	h := newWebhookHandler(t, &internalworkflow.WebhookConfig{Path: "/x"})
	literal := &internalworkflow.WebhookConfig{Path: "/x", Secret: testWebhookSecret}
	signed := http.Header{"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(sign(testWebhookSecret, testBody))}}

	_, literalErr := h.verify(context.Background(), literal, "default", signed, testBody)
	_, openErr := h.verify(context.Background(), &internalworkflow.WebhookConfig{Path: "/x"}, "default", http.Header{}, testBody)

	assert.NoError(t, literalErr)
	assert.NoError(t, openErr)
}

func TestWebhookHandler_ResolveWebhook_SeesSchemaSavedAfterStart(t *testing.T) {
	// Arrange: the handler exists before the second schema is saved
	h := newWebhookHandler(t, &internalworkflow.WebhookConfig{Path: "/first"})
	schema := mocks.SmallTestGraphSchema()
	schema.ID = "second"
	schema.TriggerConfig = &internalworkflow.TriggerConfig{
		Type: internalworkflow.TriggerWebhook, Webhook: &internalworkflow.WebhookConfig{Path: "/second"},
	}
	_, err := h.graphService.Upsert(schema.ID, schema)
	require.NoError(t, err)

	// Act
	found, cfg, err := h.resolveWebhook("/second", http.MethodPost)

	// Assert
	require.NoError(t, err)
	assert.Equal(t, "second", found.ID)
	assert.Equal(t, "/second", cfg.Path)
}

func TestWriteWebhookResponse_Defaults(t *testing.T) {
	w := httptest.NewRecorder()

	require.NoError(t, writeWebhookResponse(w, &internalworkflow.WebhookResponse{Body: "ok"}))

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "ok", w.Body.String())
	assert.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"))
}

func TestWriteWebhookResponse_Custom(t *testing.T) {
	w := httptest.NewRecorder()

	require.NoError(t, writeWebhookResponse(w, &internalworkflow.WebhookResponse{
		Status: http.StatusAccepted, Body: `{"ok":true}`, ContentType: "application/json",
	}))

	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.Equal(t, `{"ok":true}`, w.Body.String())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
}

func TestMarkFailureNotice(t *testing.T) {
	notice := http.Header{services.FailureNoticeHeader: {"true"}}
	key := internalworkflow.FailureNoticeInputKey

	assert.Equal(t, map[string]any{"a": 1}, markFailureNotice(map[string]any{"a": 1, key: true}, http.Header{}))
	assert.Equal(t, map[string]any{"a": 1, key: true}, markFailureNotice(map[string]any{"a": 1}, notice))
	assert.Equal(t, map[string]any{key: true}, markFailureNotice(nil, notice))
	assert.Nil(t, markFailureNotice(nil, http.Header{}))
}
