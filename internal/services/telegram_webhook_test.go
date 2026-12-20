package services

import (
	"context"
	"errors"
	"testing"

	"github.com/open-source-cloud/fuse/internal/dtos"
	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type setCall struct {
	token, url, secret string
	updates            []string
	drop               bool
}

type fakeTelegramAPI struct {
	sets    []setCall
	deletes []string
	setErr  error
}

func (f *fakeTelegramAPI) SetWebhook(_ context.Context, token, url, secretToken string, allowedUpdates []string, dropPending bool) error {
	f.sets = append(f.sets, setCall{token: token, url: url, secret: secretToken, updates: allowedUpdates, drop: dropPending})
	return f.setErr
}

func (f *fakeTelegramAPI) DeleteWebhook(_ context.Context, token string) error {
	f.deletes = append(f.deletes, token)
	return nil
}

func telegramStore(t *testing.T) secrets.SecretStore {
	t.Helper()
	ctx := context.Background()
	store := secrets.NewMemorySecretStore()
	scope := secrets.Scope{Environment: "prod"}
	for name, value := range map[string]string{
		secrets.CredentialSecretName("support-bot", "token"):         "111:AAA",
		secrets.CredentialSecretName("support-bot", "webhookSecret"): "s3cret_token",
		secrets.CredentialSecretName("sales-bot", "token"):           "222:BBB",
	} {
		require.NoError(t, store.Set(ctx, scope, name, value))
	}
	return store
}

func telegramTrigger(path, bot string) *workflow.TriggerConfig {
	return &workflow.TriggerConfig{
		Type: workflow.TriggerWebhook,
		Webhook: &workflow.WebhookConfig{
			Path:        path,
			Secret:      "{{credential:support-bot.webhookSecret}}",
			Environment: "prod",
			Verify:      &workflow.WebhookVerify{Type: workflow.WebhookVerifyToken},
			Telegram: &workflow.WebhookTelegram{
				Token:          "{{credential:" + bot + ".token}}",
				AllowedUpdates: []string{"message", "callback_query"},
			},
		},
	}
}

func TestTelegramWebhookSync_SetsWebhookOnSave(t *testing.T) {
	api := &fakeTelegramAPI{}
	sync := NewTelegramWebhookSync(api, telegramStore(t), "https://api.example.com/fuse/", "default")

	res := sync.Sync(context.Background(), nil, telegramTrigger("/telegram/support", "support-bot"))

	require.NotNil(t, res)
	assert.Equal(t, dtos.TelegramWebhookSet, res.Action, res.Error)
	assert.Equal(t, "https://api.example.com/fuse/v1/hooks/telegram/support", res.URL)
	require.Len(t, api.sets, 1)
	assert.Equal(t, setCall{token: "111:AAA", url: res.URL, secret: "s3cret_token", updates: []string{"message", "callback_query"}}, api.sets[0])
	assert.Empty(t, api.deletes)
}

func TestTelegramWebhookSync_DeletesWhenTheTriggerGoesAway(t *testing.T) {
	api := &fakeTelegramAPI{}
	sync := NewTelegramWebhookSync(api, telegramStore(t), "https://api.example.com", "default")

	res := sync.Sync(context.Background(), telegramTrigger("/telegram/support", "support-bot"), &workflow.TriggerConfig{Type: workflow.TriggerHTTP})

	require.NotNil(t, res)
	assert.Equal(t, dtos.TelegramWebhookDeleted, res.Action)
	assert.Equal(t, []string{"111:AAA"}, api.deletes)
	assert.Empty(t, api.sets)
}

func TestTelegramWebhookSync_ReleasesTheOldBotWhenTheBotChanges(t *testing.T) {
	api := &fakeTelegramAPI{}
	sync := NewTelegramWebhookSync(api, telegramStore(t), "https://api.example.com", "default")

	res := sync.Sync(context.Background(), telegramTrigger("/telegram/support", "support-bot"), telegramTrigger("/telegram/support", "sales-bot"))

	assert.Equal(t, dtos.TelegramWebhookSet, res.Action, res.Error)
	assert.Equal(t, "222:BBB", api.sets[0].token)
	assert.Equal(t, []string{"111:AAA"}, api.deletes)
}

func TestTelegramWebhookSync_NothingToDo(t *testing.T) {
	api := &fakeTelegramAPI{}
	sync := NewTelegramWebhookSync(api, telegramStore(t), "https://api.example.com", "default")

	assert.Nil(t, sync.Sync(context.Background(), nil, &workflow.TriggerConfig{Type: workflow.TriggerHTTP}))
	assert.Nil(t, sync.Sync(context.Background(), nil, nil))
	assert.Empty(t, api.sets)
}

func TestTelegramWebhookSync_ReportsErrors(t *testing.T) {
	tests := []struct {
		name      string
		publicURL string
		trigger   func() *workflow.TriggerConfig
		setErr    error
		want      string
	}{
		{name: "no public url", trigger: func() *workflow.TriggerConfig { return telegramTrigger("/t", "support-bot") }, want: "PUBLIC_URL"},
		{name: "missing credential", publicURL: "https://x", trigger: func() *workflow.TriggerConfig { return telegramTrigger("/t", "nope-bot") }, want: "resolve telegram token"},
		{name: "no secret", publicURL: "https://x", trigger: func() *workflow.TriggerConfig {
			tc := telegramTrigger("/t", "support-bot")
			tc.Webhook.Secret = ""
			return tc
		}, want: "needs a secret"},
		{name: "wrong verify", publicURL: "https://x", trigger: func() *workflow.TriggerConfig {
			tc := telegramTrigger("/t", "support-bot")
			tc.Webhook.Verify = nil
			return tc
		}, want: `"type": "token"`},
		{name: "bot api error", publicURL: "https://x", trigger: func() *workflow.TriggerConfig { return telegramTrigger("/t", "support-bot") }, setErr: errors.New("telegram setWebhook: 401 Unauthorized"), want: "401 Unauthorized"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeTelegramAPI{setErr: tt.setErr}
			sync := NewTelegramWebhookSync(api, telegramStore(t), tt.publicURL, "default")

			res := sync.Sync(context.Background(), nil, tt.trigger())

			require.NotNil(t, res)
			assert.Equal(t, dtos.TelegramWebhookFailed, res.Action)
			assert.Contains(t, res.Error, tt.want)
			assert.NotContains(t, res.Error, "111:AAA")
			assert.NotContains(t, res.Error, "s3cret_token")
		})
	}
}
