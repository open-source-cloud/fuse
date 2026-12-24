package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/openai/openai-go/v3/option"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/anthropicmodel"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"

	fusehttp "github.com/open-source-cloud/fuse/pkg/http"
)

// Provider registry keys. These are the names nodes use in their "provider" input, and the values
// matched against LLM_DEFAULT_PROVIDER.
const (
	ProviderOpenAI     = "openai"
	ProviderOpenRouter = "openrouter"
	ProviderOllama     = "ollama"
	ProviderGemini     = "gemini"
	ProviderAnthropic  = "anthropic"
)

// noAPIKey stands for "this provider has no key". It keeps the SDKs from falling back to a key found
// in the process environment, which belongs to another backend.
const noAPIKey = "none"

// geminiOpenAISuffix ends the base URL of Gemini's OpenAI-compatible endpoint, which Fuse used
// before it spoke Gemini's own protocol. Configurations that still name it keep working.
const geminiOpenAISuffix = "/openai"

// ErrNoModel is returned when neither the node nor the provider configuration names a model.
var ErrNoModel = errors.New("no model specified and no default configured")

// Config is the resolved configuration of one provider.
type Config struct {
	// Name is the provider's registry key.
	Name string
	// APIKey may be empty for backends that need none, such as Ollama.
	APIKey string
	// BaseURL overrides the backend's default endpoint.
	BaseURL string
	// Model is used when a node does not name one.
	Model string
	// JSONSchemaOutput is what Provider.JSONSchemaOutput returns.
	JSONSchemaOutput bool
	// PromptCache is how long Anthropic keeps the start of a prompt, "5m" or "1h". Empty turns it
	// off. The other backends decide themselves what they cache.
	PromptCache string
}

// newModelFunc builds an adk-go model for one backend.
type newModelFunc func(ctx context.Context, name string, cfg Config, client *http.Client) (model.LLM, error)

// provider is the Provider of every backend; they differ only in how a model is built.
type provider struct {
	cfg      Config
	client   *http.Client
	newModel newModelFunc
}

// NewProvider returns the provider cfg describes. Anthropic and Gemini use their own protocol; every
// other name is an OpenAI-compatible Chat Completions endpoint.
func NewProvider(cfg Config) Provider {
	if cfg.Name == ProviderOpenRouter && cfg.BaseURL == "" {
		cfg.BaseURL = defaultOpenRouterURL
	}
	client := fusehttp.NewTracingClient()
	client.Transport = receiptTransport{base: client.Transport}
	p := &provider{cfg: cfg, client: client, newModel: newChatCompletionsModel}
	switch cfg.Name {
	case ProviderOpenRouter:
		return openRouter{p}
	case ProviderAnthropic:
		p.newModel = newAnthropicModel
	case ProviderGemini:
		if !strings.HasSuffix(strings.TrimRight(cfg.BaseURL, "/"), geminiOpenAISuffix) {
			p.newModel = newGeminiModel
		}
	}
	return p
}

// Name returns the provider's registry key.
func (p *provider) Name() string { return p.cfg.Name }

// JSONSchemaOutput reports whether structured answers use the backend's own JSON output.
func (p *provider) JSONSchemaOutput() bool { return p.cfg.JSONSchemaOutput }

// Model returns the model called name, or the default model when name is empty.
func (p *provider) Model(ctx context.Context, name string) (model.LLM, error) {
	if name == "" {
		name = p.cfg.Model
	}
	if name == "" {
		return nil, fmt.Errorf("llm[%s]: %w", p.cfg.Name, ErrNoModel)
	}
	m, err := p.newModel(ctx, name, p.cfg, p.client)
	if err != nil {
		return nil, fmt.Errorf("llm[%s]: %w", p.cfg.Name, err)
	}
	return m, nil
}

func newChatCompletionsModel(ctx context.Context, name string, cfg Config, client *http.Client) (model.LLM, error) {
	conf := &openaimodel.ClientConfig{
		APIKey:     cfg.APIKey,
		BaseURL:    cfg.BaseURL,
		HTTPClient: client,
		API:        openaimodel.APIChatCompletions,
	}
	// Only OpenAI itself may use the OPENAI_API_KEY of the process.
	if cfg.APIKey == "" && cfg.Name != ProviderOpenAI {
		conf.APIKey = noAPIKey
		conf.Options = []option.RequestOption{option.WithHeaderDel("Authorization")}
	}
	return openaimodel.NewModel(ctx, name, conf)
}

func newAnthropicModel(ctx context.Context, name string, cfg Config, client *http.Client) (model.LLM, error) {
	conf := anthropicmodel.ClientConfig{
		APIKey:     cfg.APIKey,
		BaseURL:    cfg.BaseURL,
		HTTPClient: client,
	}
	if cfg.PromptCache != "" {
		conf.PromptCache = &anthropicmodel.PromptCacheConfig{TTL: anthropicmodel.PromptCacheTTL(cfg.PromptCache)}
	}
	return anthropicmodel.NewModel(ctx, name, conf)
}

func newGeminiModel(ctx context.Context, name string, cfg Config, client *http.Client) (model.LLM, error) {
	return gemini.NewModel(ctx, name, &genai.ClientConfig{
		APIKey:      cfg.APIKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPClient:  client,
		HTTPOptions: genai.HTTPOptions{BaseURL: cfg.BaseURL},
	})
}
