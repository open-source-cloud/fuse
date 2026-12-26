package http_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"

	fusehttp "github.com/open-source-cloud/fuse/internal/packages/functions/http"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestRequestFunction_FailureSaysOnlyWhatWentWrong(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tests := []struct{ name, host, want string }{
		{"no connection", closed.URL, "refused"},
		{"address that does not parse", "http://name:private#x@host", "not a valid URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logged bytes.Buffer
			previous := log.Logger
			log.Logger = zerolog.New(&logged)
			t.Cleanup(func() { log.Logger = previous })
			input, err := workflow.NewFunctionInputWith(map[string]any{
				"host": tt.host, "path": "/private-path?q=private-query", "method": "POST",
				"body": "private-body", "headers": map[string]any{"X-Test": "private-header"},
			})
			require.NoError(t, err)

			result, err := fusehttp.RequestFunction(workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", input))

			require.NoError(t, err)
			require.Equal(t, workflow.FunctionError, result.Output.Status)
			require.Contains(t, result.Output.Data["error"], tt.want)
			require.NotContains(t, result.Output.Data["error"], "private")
			require.Contains(t, logged.String(), "HTTP request failed")
			require.NotContains(t, logged.String(), "private")
		})
	}
}

func TestRequestFunction_SendsTheKeyOfTheStep(t *testing.T) {
	tests := []struct {
		name, method string
		headers      map[string]any
		option       string
		header, want string
	}{
		{name: "post", method: "post", header: "Idempotency-Key", want: "step-key"},
		{name: "get", method: "GET", header: "Idempotency-Key"},
		{name: "the node gives it", method: "POST", headers: map[string]any{"idempotency-key": "mine"}, header: "Idempotency-Key", want: "mine"},
		{name: "another name", method: "POST", headers: map[string]any{"X-Test": "1"}, option: "X-Idempotency-Key", header: "X-Idempotency-Key", want: "step-key"},
		{name: "turned off", method: "POST", option: "none", header: "Idempotency-Key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got http.Header
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header }))
			t.Cleanup(srv.Close)
			input, err := workflow.NewFunctionInputWith(map[string]any{
				"host": srv.URL, "path": "/pay", "method": tt.method, "headers": tt.headers, "idempotencyHeader": tt.option,
			})
			require.NoError(t, err)
			info := workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", input)
			info.StepKey = "step-key"

			result, err := fusehttp.RequestFunction(info)

			require.NoError(t, err)
			require.Equal(t, workflow.FunctionSuccess, result.Output.Status, result.Output.Data)
			require.Equal(t, tt.want, got.Get(tt.header))
		})
	}
}

func TestRequestFunction_ReadsTheAnswer(t *testing.T) {
	tests := []struct {
		name, contentType string
		body              string
		asText            bool
		wantJSON          any
		wantText          any
		wantError         string
	}{
		{name: "object", contentType: "application/json", body: `{"a":1}`, wantJSON: map[string]any{"a": 1.0}},
		{name: "list", contentType: "application/json; charset=utf-8", body: `[{"a":1},{"a":2}]`,
			wantJSON: []any{map[string]any{"a": 1.0}, map[string]any{"a": 2.0}}},
		{name: "single value", contentType: "application/json", body: `7`, wantJSON: 7.0},
		{name: "a JSON format of its own", contentType: "application/problem+json", body: `{"title":"no"}`, wantJSON: map[string]any{"title": "no"}},
		{name: "says JSON and is not", contentType: "application/json", body: `oops`, wantJSON: map[string]any{}},
		{name: "not JSON", contentType: "text/plain", body: `[1]`, wantJSON: map[string]any{}},
		{name: "text", contentType: "text/csv", body: "a;b", asText: true, wantJSON: map[string]any{}, wantText: "a;b"},
		{name: "text in another charset", contentType: "text/plain; charset=iso-8859-1", body: "S\xe3o Paulo", asText: true,
			wantJSON: map[string]any{}, wantText: "São Paulo"},
		{name: "empty text", contentType: "text/plain", asText: true, wantJSON: map[string]any{}, wantText: ""},
		{name: "binary as text", contentType: "application/octet-stream", body: "\x00\x01\x02", asText: true, wantError: "not text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)
			input, err := workflow.NewFunctionInputWith(map[string]any{"host": srv.URL, "path": "/", "method": "GET", "asText": tt.asText})
			require.NoError(t, err)

			result, _ := fusehttp.RequestFunction(workflow.NewExecutionInfo("wf", workflow.NewExecID(1), "development", input))

			data := result.Output.Data
			if tt.wantError != "" {
				require.Equal(t, workflow.FunctionError, result.Output.Status)
				require.Contains(t, data["error"], tt.wantError)
				return
			}
			require.Equal(t, workflow.FunctionSuccess, result.Output.Status)
			require.Equal(t, tt.wantJSON, data["json"])
			require.Equal(t, tt.wantText, data["text"])
			require.Equal(t, tt.asText, data["body"] == nil, "the body comes once")
		})
	}
}
