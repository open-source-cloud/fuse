package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// ErrPublicURLRequired is returned when a schema asks for a Telegram webhook and PUBLIC_URL is not set.
var ErrPublicURLRequired = errors.New("PUBLIC_URL is not set, so the engine cannot tell Telegram where to send updates; set it or run telegram/set-webhook by hand")

type (
	// TelegramWebhookAPI is the slice of the Bot API the sync uses.
	TelegramWebhookAPI interface {
		SetWebhook(ctx context.Context, token, url, secretToken string, allowedUpdates []string, dropPending bool) error
		DeleteWebhook(ctx context.Context, token string) error
	}

	// TelegramWebhookSync points Telegram bots at the webhook routes of saved schemas (issue #158).
	TelegramWebhookSync interface {
		// Sync compares the trigger before and after a save or a version activation and sets or
		// deletes the bot's webhook. It returns nil when neither side has a Telegram webhook.
		Sync(ctx context.Context, before, after *workflow.TriggerConfig) *dtos.TelegramWebhookResult
	}

	// DefaultTelegramWebhookSync resolves credentials from the secret store.
	DefaultTelegramWebhookSync struct {
		api                TelegramWebhookAPI
		secrets            secrets.SecretStore
		publicURL          string
		defaultEnvironment string
	}
)

// NewTelegramWebhookSync returns the sync. publicURL is PUBLIC_URL; defaultEnvironment scopes
// references of triggers without an environment.
func NewTelegramWebhookSync(api TelegramWebhookAPI, store secrets.SecretStore, publicURL, defaultEnvironment string) *DefaultTelegramWebhookSync {
	return &DefaultTelegramWebhookSync{
		api:                api,
		secrets:            store,
		publicURL:          strings.TrimRight(strings.TrimSpace(publicURL), "/"),
		defaultEnvironment: defaultEnvironment,
	}
}

// Sync implements TelegramWebhookSync.
func (s *DefaultTelegramWebhookSync) Sync(ctx context.Context, before, after *workflow.TriggerConfig) *dtos.TelegramWebhookResult {
	prev, next := telegramWebhook(before), telegramWebhook(after)
	switch {
	case next != nil:
		res := s.set(ctx, next)
		if prev != nil && res.Error == "" {
			s.releaseOldBot(ctx, prev, next)
		}
		return res
	case prev != nil:
		return s.delete(ctx, prev)
	default:
		return nil
	}
}

func (s *DefaultTelegramWebhookSync) set(ctx context.Context, wh *workflow.WebhookConfig) *dtos.TelegramWebhookResult {
	if s.publicURL == "" {
		return failed("", ErrPublicURLRequired)
	}
	url := s.publicURL + "/v1/hooks/" + strings.TrimLeft(wh.Path, "/")
	env := s.environment(wh)
	token, err := s.resolve(ctx, env, wh.Telegram.Token, "token")
	if err != nil {
		return failed(url, err)
	}
	if strings.TrimSpace(wh.Secret) == "" {
		return failed(url, errors.New("the webhook trigger needs a secret, sent to Telegram as secret_token and checked with verify type token"))
	}
	if wh.Verify == nil || wh.Verify.Type != workflow.WebhookVerifyToken {
		return failed(url, errors.New(`set "verify": {"type": "token"} on the webhook trigger so Telegram's secret header is checked`))
	}
	secret, err := s.resolve(ctx, env, wh.Secret, "secret")
	if err != nil {
		return failed(url, err)
	}
	if err := s.api.SetWebhook(ctx, token, url, secret, wh.Telegram.AllowedUpdates, wh.Telegram.DropPendingUpdates); err != nil {
		return failed(url, err)
	}
	return &dtos.TelegramWebhookResult{Action: dtos.TelegramWebhookSet, URL: url}
}

func (s *DefaultTelegramWebhookSync) delete(ctx context.Context, wh *workflow.WebhookConfig) *dtos.TelegramWebhookResult {
	token, err := s.resolve(ctx, s.environment(wh), wh.Telegram.Token, "token")
	if err != nil {
		return failed("", err)
	}
	if err := s.api.DeleteWebhook(ctx, token); err != nil {
		return failed("", err)
	}
	return &dtos.TelegramWebhookResult{Action: dtos.TelegramWebhookDeleted}
}

// releaseOldBot deletes the webhook of the previous bot when the trigger moved to another bot,
// so the old one stops posting to a route that now checks a different secret.
func (s *DefaultTelegramWebhookSync) releaseOldBot(ctx context.Context, prev, next *workflow.WebhookConfig) {
	if prev.Telegram.Token == next.Telegram.Token && s.environment(prev) == s.environment(next) {
		return
	}
	oldToken, err := s.resolve(ctx, s.environment(prev), prev.Telegram.Token, "token")
	if err != nil {
		return
	}
	newToken, err := s.resolve(ctx, s.environment(next), next.Telegram.Token, "token")
	if err != nil || oldToken == newToken {
		return
	}
	_ = s.api.DeleteWebhook(ctx, oldToken)
}

func (s *DefaultTelegramWebhookSync) environment(wh *workflow.WebhookConfig) string {
	if wh.Environment != "" {
		return wh.Environment
	}
	return s.defaultEnvironment
}

// resolve replaces secret and credential references in value. The error names the field, never
// a value.
func (s *DefaultTelegramWebhookSync) resolve(ctx context.Context, environment, value, field string) (string, error) {
	if !secrets.HasSecretRef(value) && !secrets.HasCredentialRef(value) {
		return value, nil
	}
	if s.secrets == nil {
		return "", fmt.Errorf("telegram %s references a credential but no secret store is configured", field)
	}
	reveal := func(name string) (string, error) {
		v, err := s.secrets.Resolve(ctx, secrets.Scope{Environment: environment}, name)
		if err != nil {
			return "", err
		}
		return v.Reveal(), nil
	}
	out, err := secrets.ReplaceSecretRefs(value, reveal)
	if err == nil {
		out, err = secrets.ReplaceCredentialRefs(out, reveal)
	}
	if err != nil {
		return "", fmt.Errorf("resolve telegram %s in environment %q: %w", field, environment, err)
	}
	return out, nil
}

func telegramWebhook(tc *workflow.TriggerConfig) *workflow.WebhookConfig {
	if tc == nil || tc.Type != workflow.TriggerWebhook || tc.Webhook == nil || tc.Webhook.Telegram == nil {
		return nil
	}
	return tc.Webhook
}

func failed(url string, err error) *dtos.TelegramWebhookResult {
	return &dtos.TelegramWebhookResult{Action: dtos.TelegramWebhookFailed, URL: url, Error: err.Error()}
}
