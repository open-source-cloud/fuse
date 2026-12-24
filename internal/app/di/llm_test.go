package di

import (
	"context"
	"testing"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProvideLLMRegistry_ResolvesKeyPerEnvironment(t *testing.T) {
	ctx := context.Background()
	store := secrets.NewMemorySecretStore()
	require.NoError(t, store.Set(ctx, secrets.Scope{Environment: "staging"}, "openai_key", "sk-staging"))

	cfg := &config.Config{
		Environment: "default",
		LLM: config.LLMConfig{
			DefaultProvider: llm.ProviderOpenAI,
			OpenAI: config.LLMProviderConfig{
				Enabled: true,
				APIKey:  "{{secret:openai_key}}",
				Model:   "gpt-4o-mini",
			},
		},
	}

	reg, err := provideLLMRegistry(cfg, store, repositories.NewMemorySpendRepository())
	require.NoError(t, err)

	// The secret resolves in the staging environment -> provider builds.
	prov, err := reg.Get(ctx, "staging", llm.ProviderOpenAI)
	require.NoError(t, err)
	assert.Equal(t, llm.ProviderOpenAI, prov.Name())

	// An environment without the secret surfaces a resolution error (not a panic).
	_, err = reg.Get(ctx, "prod", llm.ProviderOpenAI)
	require.Error(t, err)
	assert.ErrorIs(t, err, secrets.ErrSecretNotFound)
}

func TestProvideLLMRegistry_ResolvesCredential(t *testing.T) {
	ctx := context.Background()
	store := secrets.NewMemorySecretStore()
	// A credential's apiKey field value lives at the reserved cred/<id>/apiKey secret name.
	require.NoError(t, store.Set(ctx, secrets.Scope{Environment: "staging"},
		secrets.CredentialSecretName("openai-prod", "apiKey"), "sk-from-credential"))

	cfg := &config.Config{
		Environment: "default",
		LLM: config.LLMConfig{
			DefaultProvider: llm.ProviderOpenAI,
			OpenAI: config.LLMProviderConfig{
				Enabled:    true,
				Credential: "openai-prod",
				Model:      "gpt-4o-mini",
			},
		},
	}

	reg, err := provideLLMRegistry(cfg, store, repositories.NewMemorySpendRepository())
	require.NoError(t, err)

	// The credential's apiKey resolves in staging -> provider builds.
	prov, err := reg.Get(ctx, "staging", llm.ProviderOpenAI)
	require.NoError(t, err)
	assert.Equal(t, llm.ProviderOpenAI, prov.Name())

	// An environment lacking the credential value surfaces a resolution error, not a panic.
	_, err = reg.Get(ctx, "prod", llm.ProviderOpenAI)
	require.Error(t, err)
	assert.ErrorIs(t, err, secrets.ErrSecretNotFound)
}

func TestProvideLLMRegistry_StaticProviderIsSingleton(t *testing.T) {
	ctx := context.Background()
	conf := config.LLMProviderConfig{Enabled: true, BaseURL: "http://localhost:11434/v1", Model: "llama3"}

	factory := newProviderFactory(llmProvider{name: llm.ProviderOllama, conf: conf}, secrets.NewMemorySecretStore(), "default")

	// No secret refs -> the provider is built once and reused (fast path), regardless of env.
	p1, err := factory(ctx, "staging")
	require.NoError(t, err)
	p2, err := factory(ctx, "prod")
	require.NoError(t, err)
	assert.Same(t, p1, p2)
}

func TestProvideLLMRegistry_RefusesInvalidSpendSettings(t *testing.T) {
	tests := map[string]config.LLMConfig{
		"negative limit": {SpendLimit: config.LLMSpendLimitConfig{DayUSD: -1}},
		"bad price":      {Prices: []string{"openai/gpt-4o=cheap"}},
	}
	for name, conf := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := provideLLMRegistry(&config.Config{LLM: conf}, secrets.NewMemorySecretStore(), repositories.NewMemorySpendRepository())
			assert.Error(t, err)
		})
	}
}

func TestProvideLLMRegistry_AppliesEngineLimit(t *testing.T) {
	cfg := &config.Config{LLM: config.LLMConfig{
		DefaultProvider: llm.ProviderOpenAI,
		OpenAI:          config.LLMProviderConfig{Enabled: true, APIKey: "k", Model: "gpt-4o"},
		SpendLimit:      config.LLMSpendLimitConfig{RunUSD: 1},
	}}
	reg, err := provideLLMRegistry(cfg, secrets.NewMemorySecretStore(), repositories.NewMemorySpendRepository())
	require.NoError(t, err)
	ctx := spend.WithRun(context.Background(), spend.Run{WorkflowID: "w", SchemaID: "s"})
	prov, err := reg.Default(ctx, "")
	require.NoError(t, err)

	_, err = prov.Model(ctx, "")

	assert.ErrorIs(t, err, spend.ErrUnknownPrice)
}
