package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/llm"
)

// backend is a stub model server that records the last request.
type backend struct {
	*httptest.Server
	path   string
	header http.Header
	body   map[string]any
}

func newBackend(t *testing.T, response string) *backend {
	t.Helper()
	b := &backend{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		b.path, b.header, b.body = r.URL.Path, r.Header, map[string]any{}
		_ = json.Unmarshal(raw, &b.body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(b.Close)
	return b
}

const (
	chatCompletion = `{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"on it",
		"tool_calls":[{"id":"call_1","type":"function","function":{"name":"fetch","arguments":"{\"path\":\"/x\"}"}}]}}],
		"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`
	anthropicMessage = `{"id":"msg_1","type":"message","role":"assistant","model":"m","stop_reason":"tool_use",
		"content":[{"type":"text","text":"on it"},{"type":"tool_use","id":"call_1","name":"fetch","input":{"path":"/x"}}],
		"usage":{"input_tokens":10,"output_tokens":3}}`
	geminiContent = `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"on it"},{"functionCall":{"id":"call_1","name":"fetch","args":{"path":"/x"}}}]}}],
		"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":1,"totalTokenCount":13}}`
)

func fetchRequest() *model.LLMRequest {
	temperature := float32(0.5)
	return &model.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText("fetch it", genai.RoleUser)},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("be brief", genai.RoleUser),
			Temperature:       &temperature,
			Tools: []*genai.Tool{{FunctionDeclarations: []*genai.FunctionDeclaration{{
				Name:        "fetch",
				Description: "fetch a path",
				ParametersJsonSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
					"required":   []string{"path"},
				},
			}}}},
			ToolConfig: &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAny}},
		},
	}
}

func generate(t *testing.T, cfg llm.Config, name string) *model.LLMResponse {
	t.Helper()
	m, err := llm.NewProvider(cfg).Model(context.Background(), name)
	require.NoError(t, err)
	for resp, err := range m.GenerateContent(context.Background(), fetchRequest(), false) {
		require.NoError(t, err)
		return resp
	}
	require.Fail(t, "no response")
	return nil
}

func TestProvider_SpeaksEachBackendsProtocol(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		baseSuffix string
		response   string
		wantPath   string
		authHeader string
		wantAuth   string
		wantForced func(body map[string]any) any
		forced     any
	}{
		{
			name: "openai", provider: llm.ProviderOpenAI, response: chatCompletion, wantPath: "/chat/completions",
			authHeader: "Authorization", wantAuth: "Bearer key",
			wantForced: func(b map[string]any) any { return b["tool_choice"] }, forced: "required",
		},
		{
			name: "openrouter", provider: llm.ProviderOpenRouter, baseSuffix: "/api/v1", response: chatCompletion, wantPath: "/api/v1/chat/completions",
			authHeader: "Authorization", wantAuth: "Bearer key",
			wantForced: func(b map[string]any) any { return b["tool_choice"] }, forced: "required",
		},
		{
			name: "gemini on its OpenAI-compatible endpoint", provider: llm.ProviderGemini, baseSuffix: "/v1beta/openai/", response: chatCompletion, wantPath: "/v1beta/openai/chat/completions",
			authHeader: "Authorization", wantAuth: "Bearer key",
			wantForced: func(b map[string]any) any { return b["tool_choice"] }, forced: "required",
		},
		{
			name: "gemini", provider: llm.ProviderGemini, response: geminiContent, wantPath: "/v1beta/models/m:generateContent",
			authHeader: "X-Goog-Api-Key", wantAuth: "key",
			wantForced: func(b map[string]any) any {
				return b["toolConfig"].(map[string]any)["functionCallingConfig"].(map[string]any)["mode"]
			}, forced: "ANY",
		},
		{
			name: "anthropic", provider: llm.ProviderAnthropic, response: anthropicMessage, wantPath: "/v1/messages",
			authHeader: "X-Api-Key", wantAuth: "key",
			wantForced: func(b map[string]any) any { return b["tool_choice"].(map[string]any)["type"] }, forced: "any",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newBackend(t, tt.response)

			resp := generate(t, llm.Config{Name: tt.provider, APIKey: "key", BaseURL: srv.URL + tt.baseSuffix, Model: "m"}, "")

			assert.Equal(t, tt.wantPath, srv.path)
			assert.Equal(t, tt.wantAuth, srv.header.Get(tt.authHeader))
			assert.Equal(t, tt.forced, tt.wantForced(srv.body))
			raw, err := json.Marshal(srv.body)
			require.NoError(t, err)
			for _, want := range []string{"be brief", "fetch it", "fetch a path", `"path"`, "0.5"} {
				assert.Contains(t, string(raw), want)
			}

			require.Len(t, resp.Content.Parts, 2)
			assert.Equal(t, "on it", resp.Content.Parts[0].Text)
			call := resp.Content.Parts[1].FunctionCall
			require.NotNil(t, call)
			assert.Equal(t, "call_1", call.ID)
			assert.Equal(t, map[string]any{"path": "/x"}, call.Args)
			assert.Equal(t, llm.Usage{PromptTokens: 10, CompletionTokens: 3, TotalTokens: 13}, llm.UsageFrom(resp.UsageMetadata))
		})
	}
}

func TestProvider_WithoutKeyNeverSendsAnotherBackendsKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "openai-key-of-the-process")
	srv := newBackend(t, chatCompletion)

	generate(t, llm.Config{Name: llm.ProviderOllama, BaseURL: srv.URL, Model: "llama"}, "")

	assert.Empty(t, srv.header.Get("Authorization"))
}

func TestProvider_ModelName(t *testing.T) {
	tests := []struct {
		name     string
		fallback string
		asked    string
		want     string
	}{
		{name: "default", fallback: "small", want: "small"},
		{name: "asked for", fallback: "small", asked: "big", want: "big"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newBackend(t, chatCompletion)

			generate(t, llm.Config{Name: llm.ProviderOllama, BaseURL: srv.URL, Model: tt.fallback}, tt.asked)

			assert.Equal(t, tt.want, srv.body["model"])
		})
	}
}

func TestProvider_NoModelErrors(t *testing.T) {
	_, err := llm.NewProvider(llm.Config{Name: llm.ProviderOllama}).Model(context.Background(), "")

	require.ErrorIs(t, err, llm.ErrNoModel)
}

func TestProvider_JSONSchemaReachesEachBackend(t *testing.T) {
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"total": map[string]any{"type": "integer"}},
		"required":   []string{"total"},
	}
	object := func(v any, keys ...string) map[string]any {
		for _, key := range keys {
			v = v.(map[string]any)[key]
		}
		return v.(map[string]any)
	}
	tests := []struct {
		provider string
		response string
		schema   func(body map[string]any) map[string]any
	}{
		{llm.ProviderOpenAI, chatCompletion, func(b map[string]any) map[string]any {
			return object(b, "response_format", "json_schema", "schema")
		}},
		{llm.ProviderAnthropic, anthropicMessage, func(b map[string]any) map[string]any {
			return object(b, "output_config", "format", "schema")
		}},
		{llm.ProviderGemini, geminiContent, func(b map[string]any) map[string]any {
			return object(b, "generationConfig", "responseJsonSchema")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			srv := newBackend(t, tt.response)
			p := llm.NewProvider(llm.Config{Name: tt.provider, APIKey: "key", BaseURL: srv.URL, Model: "m", JSONSchemaOutput: true})
			assert.True(t, p.JSONSchemaOutput())
			m, err := p.Model(t.Context(), "")
			require.NoError(t, err)

			for _, err := range m.GenerateContent(t.Context(), &model.LLMRequest{
				Contents: []*genai.Content{genai.NewContentFromText("how much?", genai.RoleUser)},
				Config:   &genai.GenerateContentConfig{ResponseMIMEType: "application/json", ResponseJsonSchema: schema},
			}, false) {
				require.NoError(t, err)
			}

			assert.Contains(t, tt.schema(srv.body)["properties"], "total")
			assert.NotContains(t, srv.body, "tools")
		})
	}
}

func TestProvider_AnthropicPromptCache(t *testing.T) {
	const cached = `{"id":"msg_1","type":"message","role":"assistant","model":"m","stop_reason":"end_turn",
		"content":[{"type":"text","text":"hi"}],
		"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":3}}`
	for _, ttl := range []string{"", "1h"} {
		t.Run("ttl "+ttl, func(t *testing.T) {
			srv := newBackend(t, cached)

			resp := generate(t, llm.Config{Name: llm.ProviderAnthropic, APIKey: "key", BaseURL: srv.URL, Model: "m", PromptCache: ttl}, "")

			raw, err := json.Marshal(srv.body["system"])
			require.NoError(t, err)
			if ttl == "" {
				assert.NotContains(t, string(raw), "cache_control")
			} else {
				assert.Contains(t, string(raw), `"cache_control":{"ttl":"1h","type":"ephemeral"}`)
			}
			assert.Equal(t, llm.Usage{PromptTokens: 100, CompletionTokens: 3, TotalTokens: 103, CachedTokens: 90}, llm.UsageFrom(resp.UsageMetadata))
		})
	}
}
