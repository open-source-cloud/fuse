package telegram

import (
	"context"
	"errors"
	"regexp"
)

// secretTokenPattern is what the Bot API accepts as secret_token: 1 to 256 of A-Z, a-z, 0-9, _ and -.
var secretTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

// ErrInvalidSecretToken is returned when a webhook secret is not a valid Bot API secret_token.
var ErrInvalidSecretToken = errors.New("telegram secret token must be 1 to 256 characters of A-Z, a-z, 0-9, _ and -")

// WebhookClient points bots at their webhook routes. The engine uses it when a schema with a
// Telegram webhook trigger is saved (issue #158).
type WebhookClient struct {
	api *client
}

// NewWebhookClient returns a client for the Bot API at base (empty uses DefaultAPIBase).
func NewWebhookClient(base string) *WebhookClient {
	if base == "" {
		base = DefaultAPIBase
	}
	return &WebhookClient{api: &client{base: base, http: newHTTPClient()}}
}

// SetWebhook calls setWebhook. Errors never include the token.
func (w *WebhookClient) SetWebhook(ctx context.Context, token, url, secretToken string, allowedUpdates []string, dropPending bool) error {
	if !secretTokenPattern.MatchString(secretToken) {
		return ErrInvalidSecretToken
	}
	params := map[string]any{"url": url, "secret_token": secretToken}
	if len(allowedUpdates) > 0 {
		params["allowed_updates"] = allowedUpdates
	}
	if dropPending {
		params["drop_pending_updates"] = true
	}
	_, err := w.api.call(ctx, token, "setWebhook", params, nil)
	return err
}

// DeleteWebhook calls deleteWebhook.
func (w *WebhookClient) DeleteWebhook(ctx context.Context, token string) error {
	_, err := w.api.call(ctx, token, "deleteWebhook", map[string]any{}, nil)
	return err
}
