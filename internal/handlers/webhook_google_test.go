package handlers

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/idtoken"
	"google.golang.org/api/option"

	"github.com/open-source-cloud/fuse/internal/messaging"
	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
)

const (
	pushAudience = "https://fuse.example.com/v1/hooks/orders"
	pushAccount  = "push@acme.iam.gserviceaccount.com"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// googleSigner signs tokens the way Google does. Its validator is Google's own library, with the
// public key of the signer in place of the ones Google publishes.
func googleSigner(t *testing.T) (sign func(claims map[string]any) string, validate googleTokenValidator) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	encode := base64.RawURLEncoding.EncodeToString
	keys := fmt.Sprintf(`{"keys":[{"kid":"k1","kty":"RSA","alg":"RS256","n":%q,"e":%q}]}`,
		encode(key.N.Bytes()), encode(big.NewInt(int64(key.E)).Bytes()))
	client := &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(keys))}, nil
	})}
	validator, err := idtoken.NewValidator(t.Context(), option.WithHTTPClient(client))
	require.NoError(t, err)
	sign = func(claims map[string]any) string {
		payload, err := json.Marshal(claims)
		require.NoError(t, err)
		content := encode([]byte(`{"alg":"RS256","typ":"JWT","kid":"k1"}`)) + "." + encode(payload)
		sum := sha256.Sum256([]byte(content))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		require.NoError(t, err)
		return content + "." + encode(signature)
	}
	return sign, validator.Validate
}

func TestVerifyGoogle(t *testing.T) {
	sign, validate := googleSigner(t)
	valid := map[string]any{
		"iss": "https://accounts.google.com", "aud": pushAudience, "email": pushAccount, "email_verified": true,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
	with := func(name string, value any) string {
		claims := maps.Clone(valid)
		claims[name] = value
		return "Bearer " + sign(claims)
	}
	cfg := &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifyGoogle, Audience: pushAudience, ServiceAccount: pushAccount}
	tests := []struct {
		name   string
		header string
		cfg    *internalworkflow.WebhookVerify
		ok     bool
	}{
		{name: "valid", header: with("sub", "1"), cfg: cfg, ok: true},
		{name: "no token", cfg: cfg},
		{name: "changed token", header: with("sub", "1") + "x", cfg: cfg},
		{name: "expired", header: with("exp", time.Now().Add(-time.Hour).Unix()), cfg: cfg},
		{name: "another audience", header: with("aud", "https://other.example.com"), cfg: cfg},
		{name: "another account", header: with("email", "push@attacker.iam.gserviceaccount.com"), cfg: cfg},
		{name: "e-mail not verified", header: with("email_verified", false), cfg: cfg},
		{name: "another issuer", header: with("iss", "https://attacker.example"), cfg: cfg},
		{name: "account not set", header: with("email", ""), cfg: &internalworkflow.WebhookVerify{Audience: pushAudience}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := verifyGoogle(t.Context(), validate, tt.cfg, http.Header{"Authorization": {tt.header}})
			if tt.ok {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, errInvalidSignature)
		})
	}
}

// savingProcess saves a workflow as soon as its trigger is sent, when save is on.
type savingProcess struct {
	recordingProcess
	mu    sync.Mutex
	save  bool
	saved map[string]bool
}

func (p *savingProcess) Send(to, message any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.save {
		trigger := message.(messaging.Message).Args.(messaging.TriggerWorkflowMessage)
		p.saved[trigger.WorkflowID.String()] = true
	}
	return p.recordingProcess.Send(to, message)
}

func (p *savingProcess) Exists(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saved[id]
}

func TestWebhookHandler_PubSubPush(t *testing.T) {
	h := newWebhookHandler(t, &internalworkflow.WebhookConfig{
		Path: "/orders", Format: internalworkflow.WebhookFormatPubSub,
		Verify: &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifyGoogle, Audience: pushAudience, ServiceAccount: pushAccount},
	})
	h.googleToken = func(_ context.Context, token, _ string) (*idtoken.Payload, error) {
		if token != "good" {
			return nil, assert.AnError
		}
		return &idtoken.Payload{Issuer: "https://accounts.google.com", Claims: map[string]any{"email": pushAccount, "email_verified": true}}, nil
	}
	process := &savingProcess{save: true, saved: map[string]bool{}}
	h.Process, h.workflows = process, process
	post := func(ctx context.Context, token, body string) int {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/hooks/orders", bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		require.NoError(t, h.HandlePost(gen.PID{}, w, mux.SetURLVars(r, map[string]string{"path": "orders"})))
		return w.Code
	}
	message := `{"message":{"data":"eyJvcmRlcklkIjo3fQ==","attributes":{"source":"shop"},"messageId":"m1","publishTime":"2026-12-24T10:00:00Z"},"subscription":"projects/acme/subscriptions/orders"}`

	assert.Equal(t, http.StatusBadRequest, post(t.Context(), "bad", message))
	assert.Equal(t, http.StatusBadRequest, post(t.Context(), "good", `{"orderId":7}`))
	assert.Empty(t, process.sent)

	assert.Equal(t, http.StatusOK, post(t.Context(), "good", message))
	assert.Equal(t, http.StatusOK, post(t.Context(), "good", message))
	require.Len(t, process.sent, 1, "a message that comes again starts nothing")
	trigger := process.sent[0].(messaging.Message).Args.(messaging.TriggerWorkflowMessage)
	assert.Equal(t, map[string]any{
		"messageId": "m1", "body": map[string]any{"orderId": float64(7)}, "attributes": map[string]any{"source": "shop"},
		"deliveryCount": 0, "driver": "pubsub", "publishedAt": "2026-12-24T10:00:00Z",
	}, trigger.Input)

	process.save = false
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	assert.Equal(t, http.StatusServiceUnavailable, post(ctx, "good", strings.Replace(message, "m1", "m2", 1)),
		"no ack before the workflow is saved")
}
