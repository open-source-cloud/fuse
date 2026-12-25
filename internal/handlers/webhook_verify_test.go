package handlers

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // testing the sha1 option
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"

	internalworkflow "github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/stretchr/testify/assert"
)

const testWebhookSecret = "test-webhook-secret" //nolint:gosec // test constant

var testBody = []byte(`{"event":"push","ref":"refs/heads/main"}`)

func sign(secret string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}

func headers(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestVerifyWebhook_DefaultHMAC(t *testing.T) {
	valid := "sha256=" + hex.EncodeToString(sign(testWebhookSecret, testBody))
	wrongSecret := "sha256=" + hex.EncodeToString(sign("other", testBody))
	tests := []struct {
		name    string
		header  http.Header
		wantErr bool
	}{
		{name: "valid", header: headers("X-Hub-Signature-256", valid)},
		{name: "invalid", header: headers("X-Hub-Signature-256", "sha256=invalid"), wantErr: true},
		{name: "missing", header: headers(), wantErr: true},
		{name: "no prefix", header: headers("X-Hub-Signature-256", valid[len("sha256="):]), wantErr: true},
		{name: "wrong secret", header: headers("X-Hub-Signature-256", wrongSecret), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header, err := verifyWebhook(nil, tt.header, testBody, testWebhookSecret, time.Now())

			assert.Equal(t, "X-Hub-Signature-256", header)
			if tt.wantErr {
				assert.ErrorIs(t, err, errInvalidSignature)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestVerifyWebhook_CustomHMAC(t *testing.T) {
	empty := ""
	sha1Mac := hmac.New(sha1.New, []byte(testWebhookSecret))
	sha1Mac.Write(testBody)

	tests := []struct {
		name   string
		cfg    *internalworkflow.WebhookVerify
		header http.Header
	}{
		{
			name:   "shopify style base64 without prefix",
			cfg:    &internalworkflow.WebhookVerify{Header: "X-Shopify-Hmac-Sha256", Encoding: "base64"},
			header: headers("X-Shopify-Hmac-Sha256", base64.StdEncoding.EncodeToString(sign(testWebhookSecret, testBody))),
		},
		{
			name:   "sha1 with prefix",
			cfg:    &internalworkflow.WebhookVerify{Header: "X-Hub-Signature", Algorithm: "sha1", Prefix: strPtr("sha1=")},
			header: headers("X-Hub-Signature", "sha1="+hex.EncodeToString(sha1Mac.Sum(nil))),
		},
		{
			name:   "default header with empty prefix",
			cfg:    &internalworkflow.WebhookVerify{Prefix: &empty},
			header: headers("X-Hub-Signature-256", hex.EncodeToString(sign(testWebhookSecret, testBody))),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := verifyWebhook(tt.cfg, tt.header, testBody, testWebhookSecret, time.Now())

			assert.NoError(t, err)
		})
	}
}

func strPtr(s string) *string { return &s }

func TestVerifyWebhook_Stripe(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	stripeHeader := func(ts int64, secret string) string {
		payload := []byte(fmt.Sprintf("%d.%s", ts, testBody))
		return fmt.Sprintf("t=%d,v1=%s,v0=ignored", ts, hex.EncodeToString(sign(secret, payload)))
	}
	cfg := &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifyStripe}

	tests := []struct {
		name    string
		header  string
		wantErr error
	}{
		{name: "valid", header: stripeHeader(now.Unix()-10, testWebhookSecret)},
		{name: "stale", header: stripeHeader(now.Unix()-301, testWebhookSecret), wantErr: errStaleSignature},
		{name: "wrong secret", header: stripeHeader(now.Unix(), "other"), wantErr: errInvalidSignature},
		{name: "garbage", header: "nonsense", wantErr: errInvalidSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header, err := verifyWebhook(cfg, headers("Stripe-Signature", tt.header), testBody, testWebhookSecret, now)

			assert.Equal(t, "Stripe-Signature", header)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestVerifyWebhook_Token(t *testing.T) {
	cfg := &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifyToken}
	const name = "X-Telegram-Bot-Api-Secret-Token"

	_, ok := verifyWebhook(cfg, headers(name, testWebhookSecret), testBody, testWebhookSecret, time.Now())
	_, wrong := verifyWebhook(cfg, headers(name, "nope"), testBody, testWebhookSecret, time.Now())
	_, missing := verifyWebhook(cfg, headers(), testBody, testWebhookSecret, time.Now())

	assert.NoError(t, ok)
	assert.ErrorIs(t, wrong, errInvalidSignature)
	assert.ErrorIs(t, missing, errInvalidSignature)
}

func TestVerifyWebhook_Svix(t *testing.T) {
	// The example of the Svix documentation, so the signature is not made by our own code.
	const (
		secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw" //nolint:gosec // the public example secret
		id     = "msg_p5jXN8AQM9LWM0D4loKWxJek"
		sent   = "1614265330"
		good   = "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="
	)
	body := []byte(`{"test": 2432232314}`)
	at := time.Unix(1614265330, 0)
	cfg := &internalworkflow.WebhookVerify{Type: internalworkflow.WebhookVerifySvix}

	tests := []struct {
		name    string
		header  http.Header
		secret  string
		now     time.Time
		wantErr error
	}{
		{name: "valid", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", good)},
		{name: "standard webhooks names", header: headers("webhook-id", id, "webhook-timestamp", sent, "webhook-signature", good)},
		{name: "second of two signatures", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", "v1,AAAA "+good)},
		{name: "stale", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", good), now: at.Add(301 * time.Second), wantErr: errStaleSignature},
		{name: "another id", header: headers("svix-id", "msg_2", "svix-timestamp", sent, "svix-signature", good), wantErr: errInvalidSignature},
		{name: "another version", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", "v2"+good[2:]), wantErr: errInvalidSignature},
		{name: "wrong secret", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", good), secret: "whsec_AAAA", wantErr: errInvalidSignature},
		{name: "secret that is not base64", header: headers("svix-id", id, "svix-timestamp", sent, "svix-signature", good), secret: "whsec_?", wantErr: errInvalidSignature},
		{name: "no headers", header: headers(), wantErr: errInvalidSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.secret == "" {
				tt.secret = secret
			}
			if tt.now.IsZero() {
				tt.now = at
			}

			_, err := verifyWebhook(cfg, tt.header, body, tt.secret, tt.now)

			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}
