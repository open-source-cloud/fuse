package di

import (
	"context"
	"fmt"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/spend"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/rs/zerolog/log"
	"go.uber.org/fx"
)

// LLMModule provides the LLM provider registry built from configuration.
var LLMModule = fx.Module(
	"llm",
	fx.Provide(provideLLMRegistry),
)

type llmProvider struct {
	name string
	conf config.LLMProviderConfig
	// promptCache is only set for Anthropic.
	promptCache string
}

// provideLLMRegistry builds an llm.Registry of per-provider factories from configuration. A
// provider's APIKey / BaseURL may be a {{secret:NAME}} reference (ADR-0031), in which case its
// factory resolves the reference from the SecretStore against the running workflow's environment
// on each call; providers with fully-static config are built once (fast path). All providers are
// disabled by default; only enabled ones are registered. Every provider is guarded by the spending
// limits (ADR-0058).
func provideLLMRegistry(cfg *config.Config, secretStore secrets.SecretStore, spent repositories.SpendRepository) (llm.Registry, error) {
	factories := make(map[string]llm.ProviderFactory)

	providers := []llmProvider{
		{name: llm.ProviderOpenAI, conf: cfg.LLM.OpenAI},
		{name: llm.ProviderOpenRouter, conf: cfg.LLM.OpenRouter},
		{name: llm.ProviderOllama, conf: cfg.LLM.Ollama},
		{name: llm.ProviderGemini, conf: cfg.LLM.Gemini},
		{name: llm.ProviderAnthropic, conf: cfg.LLM.Anthropic, promptCache: cfg.LLM.AnthropicPromptCache},
	}
	for _, p := range providers {
		if !p.conf.Enabled {
			continue
		}
		factories[p.name] = newProviderFactory(p, secretStore, cfg.Environment)
		log.Info().Str("provider", p.name).Str("model", p.conf.Model).Msg("LLM provider registered")
	}

	if len(factories) == 0 {
		log.Info().Msg("no LLM providers enabled; ai nodes will be unavailable")
	}

	prices, err := spend.ParsePrices(cfg.LLM.Prices)
	if err != nil {
		return nil, fmt.Errorf("LLM_PRICES: %w", err)
	}
	limit := cfg.LLM.SpendLimit
	guard, err := spend.NewGuard(spent, limit.RunUSD, limit.DayUSD, limit.MonthUSD, prices)
	if err != nil {
		return nil, fmt.Errorf("LLM_SPEND_LIMIT: %w", err)
	}
	return spend.NewRegistry(llm.NewRegistry(factories, cfg.LLM.DefaultProvider), guard), nil
}

// newProviderFactory returns a factory for one provider. When the config has no {{secret:NAME}} or
// {{credential:ID.FIELD}} references the provider is built once and the factory returns that
// singleton (preserving the previous static behavior). Otherwise the factory resolves the
// references per call against the given environment (falling back to defaultEnv when empty) and
// builds a fresh provider.
func newProviderFactory(p llmProvider, store secrets.SecretStore, defaultEnv string) llm.ProviderFactory {
	name, conf := p.name, p.conf
	// A configured credential id supplies the apiKey as a credential reference (ADR-0031) when the
	// key is not set explicitly; it then resolves like any other reference, per environment. Only
	// apiKey is mapped automatically — a base URL is provider-specific and rarely part of a
	// credential, so set BASE_URL={{credential:<id>.baseUrl}} explicitly if needed.
	if conf.Credential != "" && conf.APIKey == "" {
		conf.APIKey = secrets.CredentialRefToken(conf.Credential, "apiKey")
	}

	build := func(apiKey, baseURL string) llm.Provider {
		return llm.NewProvider(llm.Config{
			Name: name, APIKey: apiKey, BaseURL: baseURL, Model: conf.Model,
			JSONSchemaOutput: conf.JSONSchemaOutput, PromptCache: p.promptCache,
		})
	}
	if !hasAnyRef(conf.APIKey) && !hasAnyRef(conf.BaseURL) {
		static := build(conf.APIKey, conf.BaseURL)
		return func(_ context.Context, _ string) (llm.Provider, error) { return static, nil }
	}

	return func(ctx context.Context, environment string) (llm.Provider, error) {
		env := environment
		if env == "" {
			env = defaultEnv
		}
		resolve := func(refName string) (string, error) {
			v, err := store.Resolve(ctx, secrets.Scope{Environment: env}, refName)
			if err != nil {
				return "", err
			}
			return v.Reveal(), nil
		}
		apiKey, err := resolveRefs(conf.APIKey, resolve)
		if err != nil {
			return nil, fmt.Errorf("llm[%s]: resolve api key for environment %q: %w", name, env, err)
		}
		baseURL, err := resolveRefs(conf.BaseURL, resolve)
		if err != nil {
			return nil, fmt.Errorf("llm[%s]: resolve base url for environment %q: %w", name, env, err)
		}
		return build(apiKey, baseURL), nil
	}
}

// hasAnyRef reports whether s contains a secret or credential reference.
func hasAnyRef(s string) bool {
	return secrets.HasSecretRef(s) || secrets.HasCredentialRef(s)
}

// resolveRefs resolves both {{secret:NAME}} and {{credential:ID.FIELD}} references in s via the
// same per-environment resolve function (credential refs map to their reserved secret name).
func resolveRefs(s string, resolve func(string) (string, error)) (string, error) {
	out, err := secrets.ReplaceSecretRefs(s, resolve)
	if err != nil {
		return "", err
	}
	return secrets.ReplaceCredentialRefs(out, resolve)
}
