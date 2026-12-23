package llm_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
)

func decide(t *testing.T, baseURL string, zeroRetention bool) (llm.Decision, error) {
	t.Helper()
	provider := llm.NewProvider(llm.Config{Name: llm.ProviderOpenRouter, APIKey: "key", BaseURL: baseURL})
	decider, ok := provider.(llm.Decider)
	require.True(t, ok, "openrouter serves decision models")
	return decider.Decide(context.Background(), llm.DecisionRequest{
		Model: "typesafe/jev-1.16",
		State: map[string]any{"text": "broken box"},
		Questions: map[string]llm.Question{
			"refund": {Type: llm.QuestionYesNo, Instructions: "Refund?", Criteria: map[string]string{"true": "broken", "false": "fine"}},
		},
		ZeroRetention: zeroRetention,
	})
}

func TestDecide_RequestAndAnswer(t *testing.T) {
	srv := newBackend(t, `{"answers":{"refund":{"type":"noul","noul":0.93,"confidence":0.8},"odd":{"type":"refusal"}},"usage":{"input_tokens":40,"output_tokens":2}}`)

	got, err := decide(t, srv.URL+"/api/v1/", true)

	require.NoError(t, err)
	assert.Equal(t, "/api/v1/decisions", srv.path)
	assert.Equal(t, "Bearer key", srv.header.Get("Authorization"))
	assert.Equal(t, map[string]any{
		"model": "typesafe/jev-1.16",
		"state": map[string]any{"text": "broken box"},
		"questions": map[string]any{"refund": map[string]any{
			"type": "noul", "instructions": "Refund?", "criteria": map[string]any{"true": "broken", "false": "fine"},
		}},
		"provider": map[string]any{"zdr": true, "data_collection": "deny"},
	}, srv.body)
	require.NotNil(t, got.Answers["refund"].Yes)
	assert.InDelta(t, 0.93, *got.Answers["refund"].Yes, 0.0001)
	assert.Nil(t, got.Answers["odd"].Yes, "a refusal has no answer")
	assert.Equal(t, llm.Usage{PromptTokens: 40, CompletionTokens: 2, TotalTokens: 42}, got.Usage)
}

func TestDecide_WithoutZeroRetentionLeavesRoutingOpen(t *testing.T) {
	srv := newBackend(t, `{"answers":{}}`)

	_, err := decide(t, srv.URL, false)

	require.NoError(t, err)
	assert.NotContains(t, srv.body, "provider")
}

func TestDecide_Errors(t *testing.T) {
	tests := []struct {
		name      string
		statuses  []int
		wantCalls int
		wantErr   string
	}{
		{name: "busy once", statuses: []int{http.StatusTooManyRequests, http.StatusOK}, wantCalls: 2},
		{name: "always down", statuses: []int{http.StatusBadGateway}, wantCalls: 3, wantErr: "status 502: try later"},
		{name: "bad request is not repeated", statuses: []int{http.StatusBadRequest}, wantCalls: 1, wantErr: "status 400: try later"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				status := tt.statuses[min(calls, len(tt.statuses)-1)]
				calls++
				w.WriteHeader(status)
				if status == http.StatusOK {
					_, _ = io.WriteString(w, `{"answers":{}}`)
					return
				}
				_, _ = io.WriteString(w, `{"error":{"message":"try later"}}`)
			}))
			defer srv.Close()

			_, err := decide(t, srv.URL, true)

			assert.Equal(t, tt.wantCalls, calls)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
